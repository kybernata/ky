package extension

import "github.com/kybernata/ky/application"

// Explicit wire projections keep the compiled API source-compatible and prevent
// accidental disclosure if the host's application types gain new fields.
type target struct {
	Store        string `json:"store_id"`
	Conversation string `json:"conversation_id"`
	Execution    string `json:"execution_id"`
}

type execution struct {
	Application string `json:"application"`
	Target      target `json:"target"`
	Directory   string `json:"directory"`
	Resumed     bool   `json:"resumed"`
	Resume      struct {
		Executable  string   `json:"executable"`
		Directory   string   `json:"directory"`
		Args        []string `json:"args"`
		Unavailable string   `json:"unavailable"`
	} `json:"resume"`
}

type snapshot struct {
	Execution execution          `json:"execution"`
	Through   application.Cursor `json:"through"`
	State     struct {
		Active           bool   `json:"active"`
		CompactionActive bool   `json:"compaction_active"`
		Phase            string `json:"phase"`
		Held             bool   `json:"held"`
		HasLastError     bool   `json:"has_last_error"`
		Title            string `json:"title"`
		TitleRevision    string `json:"title_revision"`
		Model            string `json:"model"`
		Provider         string `json:"provider"`
	} `json:"state"`
}

type message struct {
	Type     string    `json:"type"`
	Target   target    `json:"target"`
	Snapshot *snapshot `json:"snapshot,omitempty"`
	Gap      *struct {
		After application.Cursor `json:"after"`
	} `json:"gap,omitempty"`
}

func wireTarget(t application.Target) target {
	return target{t.Store, t.Conversation, t.Execution}
}

func stateMessage(t application.Target, u application.Update) message {
	m := message{Type: "execution.state", Target: wireTarget(t)}
	if u.Gap != nil {
		m.Gap = &struct {
			After application.Cursor `json:"after"`
		}{u.Gap.After}
	}
	if s := u.Snapshot; s != nil {
		v := &snapshot{Through: s.Through}
		v.Execution = execution{Application: s.Execution.Application, Target: wireTarget(s.Execution.Target), Directory: s.Execution.Directory, Resumed: s.Execution.Resumed}
		v.Execution.Resume.Executable, v.Execution.Resume.Directory = s.Execution.Resume.Executable, s.Execution.Resume.Directory
		v.Execution.Resume.Args, v.Execution.Resume.Unavailable = s.Execution.Resume.Args, s.Execution.Resume.Unavailable
		v.State.Active, v.State.CompactionActive, v.State.Phase = s.State.Active, s.State.CompactionActive, s.State.Phase
		v.State.Held, v.State.HasLastError = s.State.Held, s.State.HasLastError
		v.State.Title, v.State.TitleRevision = s.State.Title, s.State.TitleRevision
		v.State.Model, v.State.Provider = s.State.Model, s.State.Provider
		m.Snapshot = v
	}
	return m
}
