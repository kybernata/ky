package harness

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

// SelectCommand keys one native provider/model switch admission, never model
// input. Provider is explicitly empty-able for the direct route; Expected
// names the caller's believed current pair — the lost-update check /v2/state
// supplies — not a revision counter.
type SelectCommand struct {
	Caller   string    `json:"caller_id"`
	ID       string    `json:"command_id"`
	Target   Target    `json:"target"`
	Provider string    `json:"provider"`
	Model    string    `json:"model"`
	Expected ModelPair `json:"expected"`
}

// SelectReceipt is committed atomically with the admission it records,
// including refusals. Decision reports applied, pending or refused — never
// that the model was used; application truth stays in model_switch records.
type SelectReceipt struct {
	Command   SelectCommand `json:"command"`
	Decision  SelectOutcome `json:"decision"`
	Error     string        `json:"error,omitempty"`
	Retention string        `json:"retention"`
}

// ErrModelPair refuses a native switch whose expected current pair is stale:
// another admitted switch landed between the caller's read and this write.
var ErrModelPair = errors.New("model_pair_changed")

// SelectReceipt looks up the original select-family key without executing it.
func (s *Store) SelectReceipt(session, caller, id string) (SelectReceipt, error) {
	var receipt SelectReceipt
	var b []byte
	err := s.db.QueryRow("SELECT receipt FROM select_commands WHERE session=? AND caller=? AND id=?", session, caller, id).Scan(&b)
	if err == nil {
		err = json.Unmarshal(b, &receipt)
	}
	return receipt, err
}

// SelectCommand admits one native provider/model switch with the title
// family's discipline: validation, store-wide keyed deduplication, exact
// target, expected-pair conflict check, then offline resolution. An admitted
// command commits its receipt inside the same transaction as the pending
// evidence or the application; a resolver refusal commits a refused receipt
// alone, because remote attempts stay inspectable even when nothing changes.
// Exact duplicate keys recover their original receipt even after the pair
// moved on; a different body under the same key conflicts. Neither path
// claims the model was ever used.
func (e *Engine) SelectCommand(c SelectCommand) (SelectReceipt, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	c.Provider, c.Model = strings.TrimSpace(c.Provider), strings.TrimSpace(c.Model)
	c.Expected.Provider, c.Expected.Model = strings.TrimSpace(c.Expected.Provider), strings.TrimSpace(c.Expected.Model)
	if c.Caller == "" || c.ID == "" || !validTarget(c.Target) || c.Model == "" || c.Expected.Model == "" {
		return SelectReceipt{}, ErrInvalid
	}
	// The native select command key is store-wide within the select family.
	var old []byte
	err := e.Store.db.QueryRow("SELECT receipt FROM select_commands WHERE caller=? AND id=?", c.Caller, c.ID).Scan(&old)
	if err == nil {
		var r SelectReceipt
		if err := json.Unmarshal(old, &r); err != nil {
			return r, err
		}
		if r.Command != c {
			return SelectReceipt{}, ErrConflict
		}
		return r, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return SelectReceipt{}, err
	}
	if c.Target != e.Target || e.closed {
		return SelectReceipt{}, ErrTarget
	}
	if current := (ModelPair{Provider: e.Session.Provider, Model: e.Session.Model}); c.Expected != current {
		return SelectReceipt{}, ErrModelPair
	}
	receipt := SelectReceipt{Command: c, Retention: "saved"}
	if e.Store.Ephemeral {
		receipt.Retention = "owner_lifetime"
	}
	var selection ModelSelection
	var options CompactionOptions
	var target ModelPair
	var refuse error
	if e.ModelSource == nil {
		refuse = errors.New("model switching is not configured for this application")
	} else {
		selection, refuse = e.ModelSource.Select(c.Provider, c.Model)
	}
	if refuse == nil {
		target, options, refuse = e.prepareSwitchLocked(c.Provider, c.Model, selection)
	}
	if refuse == nil {
		if _, err := e.commitSwitchLocked("", "native_command", target, selection, options, &receipt); err != nil {
			return SelectReceipt{}, err
		}
		return receipt, nil
	}
	receipt.Decision, receipt.Error = SelectRefused, refuse.Error()
	b, err := json.Marshal(receipt)
	if err != nil {
		return receipt, err
	}
	if _, err := e.Store.db.Exec("INSERT INTO select_commands VALUES (?,?,?,?)", c.Caller, c.ID, e.Session.ID, b); err != nil {
		return receipt, err
	}
	return receipt, nil
}
