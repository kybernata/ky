package harness

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// Native is a local foreground-owner interface, not an execution daemon.
type Native struct {
	server     *http.Server
	listener   net.Listener
	Descriptor string
	Socket     string
}

// Listen publishes discovery only after the owner's socket is listening.
func Listen(e *Engine, directory string) (*Native, error) {
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return nil, err
	}
	info, err := os.Stat(directory)
	if err != nil || info.Mode().Perm()&0o077 != 0 {
		return nil, errors.New("native discovery directory must be private (mode 0700)")
	}
	// An owner that dies without cleanup leaves a descriptor and socket behind,
	// and every later reader pays for them. Remove the provably dead pairs
	// before publishing this one, so a backlog cannot outlive an owner start.
	sweepStale(directory, time.Now())
	n := &Native{Socket: filepath.Join(directory, e.Target.Execution+socketExtension), Descriptor: filepath.Join(directory, e.Target.Execution+descriptorExtension)}
	n.listener, err = net.Listen("unix", n.Socket)
	if err != nil {
		return nil, err
	}
	if err = os.Chmod(n.Socket, 0o600); err != nil {
		_ = n.listener.Close()
		return nil, err
	}
	e.mu.Lock()
	e.DiscoveryDirectory = directory
	e.mu.Unlock()
	n.server = &http.Server{Handler: NativeHandler(e), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = n.server.Serve(n.listener) }()
	descriptor := struct {
		Protocol  string   `json:"protocol"`
		Protocols []string `json:"protocols"`
		Socket    string   `json:"socket"`
		PID       int      `json:"pid"`
		State     State    `json:"initial_state"`
	}{"ky-local-v1", []string{"ky-local-v1", "ky-local-v2"}, n.Socket, os.Getpid(), e.State()}
	b, err := json.MarshalIndent(descriptor, "", "  ")
	if err == nil {
		err = os.WriteFile(n.Descriptor+".tmp", b, 0o600)
	}
	if err == nil {
		err = os.Rename(n.Descriptor+".tmp", n.Descriptor)
	}
	if err != nil {
		_ = n.Close()
		return nil, err
	}
	return n, nil
}

// NativeHandler serves the owner's native API without acquiring a listener.
func NativeHandler(e *Engine) http.Handler {
	mux := http.NewServeMux()
	write := func(w http.ResponseWriter, value any, err error) {
		w.Header().Set("Content-Type", "application/json")
		if err != nil {
			code := http.StatusInternalServerError
			switch {
			case errors.Is(err, sql.ErrNoRows):
				code = http.StatusNotFound
			case errors.Is(err, ErrConflict), errors.Is(err, ErrTarget), errors.Is(err, ErrTitleRevision), errors.Is(err, ErrModelPair):
				code = http.StatusConflict
			case errors.Is(err, ErrInvalid):
				code = http.StatusBadRequest
			}
			w.WriteHeader(code)
			value = map[string]string{"error": err.Error()}
		}
		_ = json.NewEncoder(w).Encode(value)
	}
	// historyHead is read after State and outside the engine mutex. A failed
	// read yields nil, which omits the field: unknown, so readers read it all.
	historyHead := func() *HistoryHead {
		h, err := e.Store.HistoryHead(e.Session.ID)
		if err != nil {
			return nil
		}
		return &h
	}
	mux.HandleFunc("GET /v1/state", func(w http.ResponseWriter, _ *http.Request) {
		state := e.State()
		write(w, struct {
			State
			HistoryHead *HistoryHead `json:"history_head,omitempty"`
		}{state, historyHead()}, nil)
	})
	mux.HandleFunc("GET /v1/history", func(w http.ResponseWriter, r *http.Request) {
		query, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil {
			write(w, nil, fmt.Errorf("%w: malformed query", ErrInvalid))
			return
		}
		if !query.Has("after") && !query.Has("limit") {
			v, err := e.Store.History(e.Session.ID)
			write(w, v, err)
			return
		}
		var after int64
		limit := -1
		if values, ok := query["after"]; ok {
			n, ok := plainDigits(values)
			if !ok {
				write(w, nil, fmt.Errorf("%w: after must be one integer >= 0", ErrInvalid))
				return
			}
			after = n
		}
		if values, ok := query["limit"]; ok {
			n, ok := plainDigits(values)
			if !ok || n < 1 || n > math.MaxInt32 {
				write(w, nil, fmt.Errorf("%w: limit must be one integer >= 1", ErrInvalid))
				return
			}
			limit = int(n)
		}
		v, err := e.Store.historyAfter(e.Session.ID, after, limit)
		write(w, v, err)
	})
	mux.HandleFunc("GET /v1/receipt", func(w http.ResponseWriter, r *http.Request) {
		v, err := e.Store.Lookup(r.URL.Query().Get("caller_id"), r.URL.Query().Get("command_id"))
		write(w, v, err)
	})
	mux.HandleFunc("POST /v1/commands", func(w http.ResponseWriter, r *http.Request) {
		var c struct {
			Caller string `json:"caller_id"`
			ID     string `json:"command_id"`
			Target Target `json:"target"`
			Kind   string `json:"kind"`
			Text   string `json:"text,omitempty"`
		}
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&c); err != nil {
			http.Error(w, "invalid command JSON", http.StatusBadRequest)
			return
		}
		v, err := e.Execute(Command{Caller: c.Caller, ID: c.ID, Target: c.Target, Kind: c.Kind, Text: c.Text, origin: "native_v1"})
		write(w, v, err)
	})
	writeV2 := func(w http.ResponseWriter, value any, err error) {
		if errors.Is(err, sql.ErrNoRows) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "not_recorded"})
			return
		}
		if err != nil && !errors.Is(err, ErrConflict) && !errors.Is(err, ErrTarget) && !errors.Is(err, ErrInvalid) && !errors.Is(err, ErrTitleRevision) && !errors.Is(err, ErrModelPair) {
			err = errors.New("storage_error")
		}
		write(w, value, err)
	}
	mux.HandleFunc("GET /v2/state", func(w http.ResponseWriter, _ *http.Request) {
		state := MessageState{State: e.State(), Capabilities: capabilities(e.ModelSource != nil)}
		state.HistoryHead = historyHead()
		writeV2(w, state, nil)
	})
	mux.HandleFunc("GET /v2/title", func(w http.ResponseWriter, _ *http.Request) { writeV2(w, e.State().Session.Title, nil) })
	mux.HandleFunc("GET /v2/title/receipt", func(w http.ResponseWriter, r *http.Request) {
		receipt, err := e.Store.TitleReceipt(e.Session.ID, r.URL.Query().Get("caller_id"), r.URL.Query().Get("command_id"))
		writeV2(w, receipt, err)
	})
	mux.HandleFunc("POST /v2/title", func(w http.ResponseWriter, r *http.Request) {
		var c TitleCommand
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&c); err != nil {
			writeV2(w, nil, ErrInvalid)
			return
		}
		var extra any
		if decoder.Decode(&extra) != io.EOF {
			writeV2(w, nil, ErrInvalid)
			return
		}
		receipt, err := e.SetTitle(c)
		writeV2(w, receipt, err)
	})
	mux.HandleFunc("GET /v2/model/receipt", func(w http.ResponseWriter, r *http.Request) {
		receipt, err := e.Store.SelectReceipt(e.Session.ID, r.URL.Query().Get("caller_id"), r.URL.Query().Get("command_id"))
		writeV2(w, receipt, err)
	})
	mux.HandleFunc("POST /v2/model", func(w http.ResponseWriter, r *http.Request) {
		var c SelectCommand
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&c); err != nil {
			writeV2(w, nil, ErrInvalid)
			return
		}
		var extra any
		if decoder.Decode(&extra) != io.EOF {
			writeV2(w, nil, ErrInvalid)
			return
		}
		receipt, err := e.SelectCommand(c)
		writeV2(w, receipt, err)
	})
	mux.HandleFunc("GET /v2/messages", func(w http.ResponseWriter, _ *http.Request) { v, err := e.Messages(); writeV2(w, v, err) })
	mux.HandleFunc("GET /v2/receipt", func(w http.ResponseWriter, r *http.Request) {
		receipt, err := e.Store.Lookup(r.URL.Query().Get("caller_id"), r.URL.Query().Get("command_id"))
		if err == nil && receipt.Target.Conversation != e.Session.ID {
			err = sql.ErrNoRows
		}
		var v MessageReceipt
		if err == nil {
			v, err = e.messageReceipt(receipt)
		}
		writeV2(w, v, err)
	})
	mux.HandleFunc("POST /v2/commands", func(w http.ResponseWriter, r *http.Request) {
		var c Command
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&c); err != nil {
			writeV2(w, nil, ErrInvalid)
			return
		}
		var extra any
		if decoder.Decode(&extra) != io.EOF || c.Kind != "message" {
			writeV2(w, nil, ErrInvalid)
			return
		}
		c.peer = true
		c.origin = "native_v2"
		receipt, err := e.Execute(c)
		var v MessageReceipt
		if err == nil {
			v, err = e.messageReceipt(receipt)
		}
		writeV2(w, v, err)
	})
	return mux
}

// Close disconnects clients; it does not stop the engine.
func (n *Native) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	err := n.server.Shutdown(ctx)
	if err != nil {
		_ = n.server.Close()
	}
	// Shutdown only closes a listener Serve had already taken over. Closing the
	// listener here and removing the socket keeps an owner that starts and stops
	// quickly from leaving an orphan socket that no descriptor names.
	_ = n.listener.Close()
	_ = os.Remove(n.Descriptor)
	_ = os.Remove(n.Descriptor + ".tmp")
	_ = os.Remove(n.Socket)
	return err
}

// RuntimeDirectory is shared only within the current OS account.
func RuntimeDirectory() string {
	if root := os.Getenv("XDG_RUNTIME_DIR"); root != "" {
		return filepath.Join(root, "ky")
	}
	return filepath.Join(os.TempDir(), fmt.Sprintf("ky-%d", os.Getuid()))
}

// plainDigits parses exactly one value made only of ASCII digits, so signs,
// spaces and other forms ParseInt would accept are refused.
func plainDigits(values []string) (int64, bool) {
	if len(values) != 1 || values[0] == "" {
		return 0, false
	}
	for _, c := range values[0] {
		if c < '0' || c > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseInt(values[0], 10, 64)
	return n, err == nil
}
