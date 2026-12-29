package harness

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Title is native conversation metadata, never an execution address.
type Title struct {
	Value    string `json:"value,omitempty"`
	Revision string `json:"revision"`
}

// TitleCommand keys one conditional native metadata write, not model input.
type TitleCommand struct {
	Caller           string `json:"caller_id"`
	ID               string `json:"command_id"`
	Target           Target `json:"target"`
	Title            string `json:"title"`
	ExpectedRevision string `json:"expected_revision"`
}

// TitleReceipt is committed atomically with the title, including for no-ops.
type TitleReceipt struct {
	Command   TitleCommand `json:"command"`
	Title     Title        `json:"title"`
	Changed   bool         `json:"changed"`
	Retention string       `json:"retention"`
}

// ErrTitleRevision refuses a stale native title edit, including stale no-ops.
var ErrTitleRevision = errors.New("title_revision_changed")

// TitleReceipt looks up the original title-family key without executing it.
func (s *Store) TitleReceipt(session, caller, id string) (TitleReceipt, error) {
	var receipt TitleReceipt
	var b []byte
	err := s.db.QueryRow("SELECT receipt FROM title_commands WHERE session=? AND caller=? AND id=?", session, caller, id).Scan(&b)
	if err == nil {
		err = json.Unmarshal(b, &receipt)
	}
	return receipt, err
}

// SetTitle neither schedules inference nor releases held input. Exact duplicate
// keys recover their original receipt even after resume or subsequent edits.
func (e *Engine) SetTitle(c TitleCommand) (TitleReceipt, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !utf8.ValidString(c.Title) || strings.ContainsFunc(c.Title, func(r rune) bool {
		return unicode.IsControl(r) || r == '\u2028' || r == '\u2029'
	}) {
		return TitleReceipt{}, ErrInvalid
	}
	c.Title = strings.TrimSpace(c.Title)
	if c.Caller == "" || c.ID == "" || !validTarget(c.Target) || c.Title == "" || c.ExpectedRevision == "" {
		return TitleReceipt{}, ErrInvalid
	}
	// The native title command key is store-wide within the title family.
	var old []byte
	err := e.Store.db.QueryRow("SELECT receipt FROM title_commands WHERE caller=? AND id=?", c.Caller, c.ID).Scan(&old)
	if err == nil {
		var r TitleReceipt
		if err := json.Unmarshal(old, &r); err != nil {
			return r, err
		}
		if r.Command != c {
			return TitleReceipt{}, ErrConflict
		}
		return r, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return TitleReceipt{}, err
	}
	if c.Target != e.Target || e.closed {
		return TitleReceipt{}, ErrTarget
	}
	tx, err := e.Store.db.Begin()
	if err != nil {
		return TitleReceipt{}, err
	}
	defer func() { _ = tx.Rollback() }()
	r := TitleReceipt{Command: c, Retention: "saved"}
	if e.Store.Ephemeral {
		r.Retention = "owner_lifetime"
	}
	if err := tx.QueryRow("SELECT value,revision FROM session_titles WHERE session=?", e.Session.ID).Scan(&r.Title.Value, &r.Title.Revision); err != nil {
		return r, err
	}
	if r.Title.Revision != c.ExpectedRevision {
		return r, ErrTitleRevision
	}
	r.Changed = r.Title.Value != c.Title
	if r.Changed {
		r.Title = Title{Value: c.Title, Revision: ID()}
		if _, err := tx.Exec("UPDATE session_titles SET value=?,revision=? WHERE session=?", r.Title.Value, r.Title.Revision, e.Session.ID); err != nil {
			return r, err
		}
	}
	b, err := json.Marshal(r)
	if err != nil {
		return r, err
	}
	if _, err := tx.Exec("INSERT INTO title_commands VALUES (?,?,?,?)", c.Caller, c.ID, e.Session.ID, b); err != nil {
		return r, err
	}
	if err := tx.Commit(); err != nil {
		return r, err
	}
	e.Session.Title = r.Title
	return r, nil
}

// setTitleTool is the model's set_title: one revision-checked write of this
// session's own title, the same one POST /v2/title makes. It reads the
// current revision just before writing unless the model names one, so it
// overwrites an earlier rename. The command ID is the run and tool call, so
// a repaired or replayed call returns its first receipt instead of writing
// again.
func (e *Engine) setTitleTool(run string, call ToolCall) (string, error) {
	var args struct {
		Title            string  `json:"title"`
		ExpectedRevision *string `json:"expected_revision"`
	}
	decoder := json.NewDecoder(strings.NewReader(call.Function.Arguments))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&args); err != nil {
		return "", err
	}
	const caller = "ky-set-title"
	id := run + ":" + call.ID
	revision := e.State().Session.Title.Revision
	var prior []byte
	if args.ExpectedRevision != nil {
		revision = *args.ExpectedRevision
	} else if e.Store.db.QueryRow("SELECT receipt FROM title_commands WHERE caller=? AND id=?", caller, id).Scan(&prior) == nil {
		// A replay repeats the revision its first attempt read.
		var first TitleReceipt
		if err := json.Unmarshal(prior, &first); err != nil {
			return "", fmt.Errorf("title not changed: %w", err)
		}
		revision = first.Command.ExpectedRevision
	}
	receipt, err := e.SetTitle(TitleCommand{Caller: caller, ID: id, Target: e.Target, Title: args.Title, ExpectedRevision: revision})
	switch {
	case errors.Is(err, ErrTitleRevision):
		now := e.State().Session.Title
		return "", fmt.Errorf("title not changed: the title changed since revision %q and is now %q at revision %q; ask the person before renaming again", revision, now.Value, now.Revision)
	case errors.Is(err, ErrInvalid):
		return "", errors.New("title not changed: a title must be non-empty text on one line, without control characters")
	case err != nil:
		return "", fmt.Errorf("title not changed: %w", err)
	}
	return string(mustJSON(map[string]any{"title": receipt.Title.Value, "revision": receipt.Title.Revision, "changed": receipt.Changed})), nil
}
