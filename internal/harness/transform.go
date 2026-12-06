package harness

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
)

// InputTransform is an immutable derivation of an admitted command, not a new
// command. Input is the effective text before Skills expansion.
type InputTransform struct {
	Reference MessageReference `json:"reference"`
	Origin    string           `json:"origin"`
	Sequence  int64            `json:"message_sequence,omitempty"`
	Original  string           `json:"original"`
	Input     string           `json:"input"`
	Steps     []TransformStep  `json:"steps,omitempty"`
	Error     string           `json:"error,omitempty"`
}

// TransformStep records each attempted hook, including uncertain completion.
type TransformStep struct {
	Extension  string `json:"extension"`
	Invocation string `json:"invocation_id"`
	Order      int    `json:"order"`
	Source     string `json:"source,omitempty"`
	Original   string `json:"original"`
	Input      string `json:"input"`
	Outcome    string `json:"outcome"`
}

// Notice is deliberately smaller than the retained provenance: no raw protocol,
// options, skill bodies or replacement text enters the ordinary transcript.
func (input InputTransform) Notice() string {
	if input.Error != "" {
		return "Input not sent · " + input.Error
	}
	if input.Input == input.Original {
		return ""
	}
	names := make([]string, 0, len(input.Steps))
	for _, step := range input.Steps {
		names = append(names, step.Extension)
	}
	return "Input transformed · " + strings.Join(names, " → ")
}

func inputTransforms(records []Record) (map[int64]InputTransform, error) {
	result := map[int64]InputTransform{}
	for _, r := range records {
		if r.Kind != "input_transform" {
			continue
		}
		var input InputTransform
		if err := json.Unmarshal(r.Data, &input); err != nil {
			return nil, err
		}
		if input.Sequence != 0 {
			result[input.Sequence] = input
		}
	}
	return result, nil
}

// transformInput runs only on the scheduler worker, never under its lock.
// An attempt record precedes child entry. Failure to capture a result must not
// cause another invocation: the command has already left the runnable queue.
func (e *Engine) transformInput(ctx context.Context, run string, c Command) (*InputTransform, error) {
	if e.Transform == nil {
		return nil, nil
	}
	input := &InputTransform{Reference: MessageReference{Target: c.Target, Caller: c.Caller, ID: c.ID}, Original: c.Text, Input: c.Text}
	input.Origin = c.origin
	if input.Origin == "" {
		input.Origin = "owner" // Local frontend or directly embedded Engine API.
	}
	if err := e.Store.Append(e.Session.ID, run, "input_transform_started", input); err != nil {
		return nil, err
	}
	err := e.Transform(ctx, c, input, func() error {
		return e.Store.Append(e.Session.ID, run, "input_transform_progress", input)
	})
	if err != nil {
		input.Error = err.Error()
		return input, err
	}
	if err := ctx.Err(); err != nil {
		input.Error = "input transformation canceled; not included; deliberately submit again with a new identity"
		return input, errors.New(input.Error)
	}
	return input, nil
}

func (s *Store) rejectTransform(c Command, run string, input *InputTransform) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if input != nil {
		_, err = tx.Exec("INSERT INTO records(session,run,kind,data) VALUES(?,?,'input_transform',?)", c.Target.Conversation, run, mustJSON(input))
	}
	if err == nil {
		_, err = tx.Exec("UPDATE commands SET delivery='not_included_transform_failed',run=? WHERE caller=? AND id=?", run, c.Caller, c.ID)
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) runHasInput(session, run string) (bool, error) {
	var included bool
	err := s.db.QueryRow("SELECT EXISTS(SELECT 1 FROM records WHERE session=? AND run=? AND kind='message' AND json_extract(data,'$.role')='user')", session, run).Scan(&included)
	return included, err
}
