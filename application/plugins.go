package application

import "context"

// Plugin attaches trusted compiled code to one execution. Start returns an empty
// Observer when unavailable; no feed, timer or goroutine is started for it.
type Plugin struct {
	Name  string
	Start func(context.Context, Execution) (Observer, error)
}

// Observer owns a passive feed and optional execution-scoped cleanup. Run must
// honor cancellation. Close runs after Run joins, not on a feed error.
type Observer struct {
	Run   func(context.Context, Feed) error
	Close func(context.Context) error
}

// Target identifies native history and its current exclusive owner.
type Target struct {
	Store, Conversation, Execution string
}

// Execution supplies detached, nonsecret native facts, not control authority.
type Execution struct {
	Application string
	Target      Target
	Directory   string
	Resumed     bool
	Resume      ResumePlan
	// ReportStatus publishes only this plugin's current execution-local status.
	// It grants no command or tool authority. Nil outside a status-aware host.
	ReportStatus func(IntegrationStatus) `json:"-"`
}

// IntegrationStatus is a current snapshot, not history or a delivery receipt.
// Name is assigned by the host. LastReportOK is unknown before any report.
// Reason may contain local paths; remote translators should omit it by default.
type IntegrationStatus struct {
	Name         string `json:"name"`
	Attached     bool   `json:"attached"`
	Resume       string `json:"resume,omitempty"`
	ReasonCode   string `json:"reason_code,omitempty"`
	Reason       string `json:"reason,omitempty"`
	LastReportOK *bool  `json:"last_report_ok,omitempty"`
}

// ResumePlan reopens saved history without inference or tool replay. A nonempty
// Unavailable reason excludes a recipe. Args omit argv[0] and credential values.
type ResumePlan struct {
	Executable, Directory string
	Args                  []string
	Unavailable           string
}

// StateView is sampled current activity, never a task-success or delivery fact.
type StateView struct {
	Active, CompactionActive bool
	Phase                    string
	Held, HasLastError       bool
	Title, TitleRevision     string
	Model, Provider          string
}

// Cursor orders publications within this execution, not native history.
type Cursor string

// Snapshot is a metadata-only, detached sample of one owner.
type Snapshot struct {
	Execution Execution
	Through   Cursor
	State     StateView
}

// Gap marks lost sampled publications, not a claim about missed native events.
type Gap struct {
	After Cursor
}

// Update contains exactly one of Snapshot or Gap. A gap is followed by a fresh
// snapshot. Unchanged samples may repeat; short native transitions may be missed.
type Update struct {
	Snapshot *Snapshot
	Gap      *Gap
}

// Feed starts with a current snapshot. A read error is not owner shutdown.
// Next is called serially by its observer; slow observers cannot block work.
type Feed interface {
	Next(context.Context) (Update, error)
}
