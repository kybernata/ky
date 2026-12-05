// Package inline presents a streaming transcript in normal terminal scrollback.
// It owns local input and presentation, never the engine's admission policy.
package inline

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/muesli/cancelreader"
	"golang.org/x/term"

	"github.com/kybernata/ky/internal/harness"
	"github.com/kybernata/ky/internal/status"
	"github.com/kybernata/ky/internal/terminalstatus"
)

type inputRead struct {
	data []byte
	err  error
}

// Run edits terminal input locally. Redirected input keeps explicit 0x04
// separators, so existing multiline streams and EOF never implicitly submit.
func Run(ctx context.Context, e *harness.Engine, name string, input io.Reader, output io.Writer, plain bool) (result error) {
	interactive := terminal(input)
	if interactive {
		fd := int(input.(interface{ Fd() uintptr }).Fd())
		state, err := term.MakeRaw(fd)
		if err != nil {
			return err
		}
		defer func() { result = errors.Join(result, term.Restore(fd, state)) }()
		if terminal(output) {
			output = terminalWriter{output}
		}
	}
	cancellableInput := input
	if f, ok := input.(*os.File); ok && !interactive {
		info, err := f.Stat()
		if err != nil {
			return err
		}
		null, _ := os.Stat(os.DevNull)
		if info.Mode().IsRegular() || null != nil && os.SameFile(info, null) {
			// epoll cannot watch regular files or /dev/null. Their finite reads
			// need no readiness wait; hide Fd to select the reader's fallback.
			cancellableInput = struct{ io.Reader }{input}
		}
	}
	reader, err := cancelreader.NewReader(cancellableInput)
	if err != nil {
		return err
	}
	e.SetPrivateInputAvailable(interactive && terminal(output))
	defer e.SetPrivateInputAvailable(false)
	ctx, cancel := context.WithCancel(ctx)
	requests := make(chan struct{})
	reads := make(chan inputRead)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-ctx.Done():
				return
			case <-requests:
			}
			b := make([]byte, 4096)
			n, err := reader.Read(b)
			select {
			case reads <- inputRead{b[:n], err}:
			case <-ctx.Done():
				return
			}
		}
	}()
	defer func() {
		cancel()
		reader.Cancel()
		<-done
		result = errors.Join(result, reader.Close())
	}()
	t := &transcript{out: output, styled: terminal(output) && os.Getenv("TERM") != "dumb" && os.Getenv("NO_COLOR") == "" && !plain, hidden: make(map[int64]bool)}
	reports := terminalstatus.Start(e, name, output)
	defer reports.Close(output)
	defer func() { t.clearProgress(); t.endLive(); result = errors.Join(result, t.err) }()
	if interactive {
		// Push Kitty disambiguation where supported. Legacy terminals ignore it;
		// Alt+Enter and Ctrl+J remain usable without enhanced-key support.
		t.write("\x1b[?2004h\x1b[>1u")
		defer func() { t.write("\x1b[<u\x1b[?2004l"); result = errors.Join(result, t.err) }()
	}
	t.heading(name + " · inline conversation")
	t.write("/status shows local integration status; //status sends literal /status.\n")
	if interactive {
		t.write("Enter sends; Shift+Enter (supported terminals), Alt+Enter or Ctrl+J adds a line.\nCtrl+X sends after the current run ends. Bracketed paste stays unsent. Ctrl+D at an empty prompt exits.\n")
	} else {
		t.write("Redirected input: byte 0x04 sends; EOF discards an unsent tail.\n")
	}
	t.write("Ctrl+C interrupts work or exits when idle (discarding unsent input). Ctrl+\\ requests compaction.\n")
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGQUIT, syscall.SIGTERM)
	defer signal.Stop(signals)
	ticker := time.NewTicker(80 * time.Millisecond)
	defer ticker.Stop()
	var draft []byte
	var pending []byte
	var prompting, reading, exhausted bool
	var edit editor
	var private *privateInputEditor
	var privateNotice string
	// Leaving with the prompt open ends its line, so later output (the resume
	// notice) starts on its own line rather than after "> ".
	defer func() {
		if !prompting {
			return
		}
		if interactive {
			width, height := promptSize(input)
			edit.pos = len(edit.draft)
			edit.draw(t, width, height)
		}
		t.write("\n")
	}()
	local := make(map[string]bool)
	caller := harness.ID()
	started := time.Now()
	busy := false
	for {
		if reports != nil {
			// One coordinator writes both transcript/editor bytes and reports.
			// A terminal rejecting optional status must not fail native work.
			_, _ = io.WriteString(output, reports.String())
		}
		if request := e.PrivateInput(); request != nil && request.ID != privateNotice && private == nil {
			privateNotice = request.ID
			t.clearProgress()
			t.endLive()
			t.write("\n")
			t.heading("Private input requested by " + clean(request.Consumer) + " · Ctrl+S to review")
			if prompting {
				edit.row = 0
				width, height := promptSize(input)
				edit.draw(t, width, height)
			}
		}
		if private != nil {
			width, height := promptSize(input)
			if private.update(t, e, pending, width, height) {
				private = nil
				t.write("\n")
				edit.row = 0
				prompting = true
				edit.draw(t, width, height)
			}
			pending = nil
			if exhausted {
				return nil
			}
		} else {
			if !prompting {
				o, err := e.Observe(t.cursor)
				if err != nil {
					return err
				}
				// Resolve only successfully admitted, locally displayed command keys.
				// Equal text from another client or an earlier invocation stays visible.
				for id := range local {
					r, err := e.Store.Lookup(caller, id)
					if err != nil {
						return err
					}
					if r.HistorySequence != 0 {
						t.hidden[r.HistorySequence] = true
						delete(local, id)
					}
				}
				t.observe(o)
				if len(o.Records) == 256 {
					continue
				}
				// An existing worker may be between runs with runnable input queued.
				working := o.State.Active || o.State.Pending > 0 && o.State.HoldReason == "" ||
					o.State.Compaction.Status == "active" || o.State.Compaction.Status == "pending"
				if working {
					if !busy {
						started = time.Now()
					}
					t.activity(o.State, started)
				} else {
					t.clearProgress()
					t.endLive()
					if o.State.HoldReason != "" {
						t.heading("Queued input held · " + o.State.HoldReason)
					}
					t.write("\n> ")
					prompting = true
				}
				busy = working
			}
			if t.err != nil {
				return t.err
			}
			if interactive && !prompting && (len(pending) > 0 || len(edit.wire) > 0) {
				// Raw-mode control keys must remain readable during inference. Typing
				// opens a local draft; as with native-started work, output then waits
				// until submission, without consuming or altering that draft.
				t.clearProgress()
				if t.liveAfter != 0 {
					t.write("\n")
					t.livePaused = true
				}
				t.write("\n> ")
				prompting = true
			}
			if interactive && prompting && (len(pending) > 0 || len(edit.wire) > 0) {
				action := edit.feed(pending)
				pending = nil
				width, height := promptSize(input)
				if action == '\r' || action == 24 {
					edit.pos = len(edit.draft)
				}
				edit.draw(t, width, height)
				switch action {
				case 19:
					if request := e.PrivateInput(); request != nil {
						private = &privateInputEditor{request: *request, edit: editor{masked: true, wire: edit.wire}}
						edit.wire = nil
						t.write("\n")
						t.heading("PRIVATE INPUT · local, ephemeral · requester: " + clean(request.Consumer))
						t.write(clean(request.Prompt) + "\nTrusted handler receives plaintext; this is not a sandbox.\nEnter delivers · Ctrl+C cancels · Ctrl+S returns after completion\n")
						continue
					}
				case '\r', 24:
					if strings.TrimSpace(string(edit.draft)) != "" {
						if localStatus(t, e, string(edit.draft)) {
							edit.draft, edit.pos, edit.row = nil, 0, 0
							prompting = false
							continue
						}
						when := ""
						if action == 24 {
							when = "after_current_run"
						}
						id := harness.ID()
						receipt, err := e.Execute(harness.Command{Caller: caller, ID: id, Target: e.Target, Kind: "message", Text: escapedInput(string(edit.draft)), When: when})
						if err != nil {
							return err
						}
						local[id] = true
						t.write("\n")
						if receipt.Wait != "" {
							t.write("Queued until the current run ends.\n")
						}
						edit.draft, edit.pos, edit.row = nil, 0, 0
						prompting = false
						continue
					}
				case 4:
					return nil
				case 3:
					select {
					case signals <- os.Interrupt:
					default:
					}
				case 28:
					select {
					case signals <- syscall.SIGQUIT:
					default:
					}
				}
			}
			// Bytes after a redirected explicit submission belong to the next draft.
			if !interactive && prompting && len(pending) > 0 {
				if end := bytes.IndexByte(pending, 4); end >= 0 {
					draft = append(draft, pending[:end]...)
					pending = pending[end+1:]
					if strings.TrimSpace(string(draft)) == "" {
						return nil
					}
					if !localStatus(t, e, string(draft)) {
						if err := submit(e, caller, escapedInput(string(draft))); err != nil {
							return err
						}
					}
					draft, prompting = nil, false
					continue
				}
				draft = append(draft, pending...)
				pending = nil
			}
			if prompting && exhausted {
				return nil // EOF discards only the remaining, unsubmitted draft.
			}
		}
		if t.err != nil {
			return t.err
		}
		if (prompting || interactive) && !reading {
			select {
			case requests <- struct{}{}:
				reading = true
			case <-ctx.Done():
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case sig := <-signals:
			if sig == syscall.SIGTERM {
				return nil // Restore raw terminal state on orderly process shutdown.
			}
			if sig == os.Interrupt && private != nil {
				private.cancel(t, e)
				continue
			}
			if sig == syscall.SIGQUIT {
				if err := e.Compact(); err != nil {
					return err
				}
				// Preserve any local input; output waits until that prompt closes.
				continue
			}
			s := e.State()
			if s.Active || s.Compaction.Status == "active" || s.Compaction.Status == "pending" {
				_, err := e.Execute(harness.Command{Caller: caller, ID: harness.ID(), Target: e.Target, Kind: "interrupt"})
				if err != nil {
					return err
				}
				if interactive && prompting && len(edit.draft) == 0 {
					t.write("\n")
					prompting = false
				}
			} else {
				return nil
			}
		case r := <-reads:
			reading = false
			pending = append(pending, r.data...)
			if r.err != nil {
				if errors.Is(r.err, io.EOF) {
					exhausted = true // Process bytes returned with EOF first.
					continue
				}
				return r.err
			}
		case <-ticker.C:
		}
	}
}

func localStatus(t *transcript, e *harness.Engine, text string) bool {
	if text != "/status" {
		return false
	}
	t.clearProgress()
	t.endLive()
	t.write("\n" + clean(strings.Join(status.Lines(e.State().Integrations), "\n")) + "\n")
	return true
}

func escapedInput(text string) string {
	if text == "//status" {
		return text[1:]
	}
	return text
}

func submit(e *harness.Engine, caller, text string) error {
	_, err := e.Execute(harness.Command{Caller: caller, ID: harness.ID(), Target: e.Target, Kind: "message", Text: text})
	return err
}

func terminal(v any) bool {
	f, ok := v.(interface{ Fd() uintptr })
	return ok && term.IsTerminal(int(f.Fd()))
}

// promptSize reads the interactive terminal's size, with a conventional fallback.
func promptSize(input io.Reader) (int, int) {
	width, height, err := term.GetSize(int(input.(interface{ Fd() uintptr }).Fd()))
	if err != nil || width == 0 || height == 0 {
		return 80, 24
	}
	return width, height
}
