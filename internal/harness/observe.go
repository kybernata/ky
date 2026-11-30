package harness

// Observation is an in-process presentation snapshot, not a public event stream.
// OutputAfter identifies the current assistant output by its preceding durable
// boundary. State's tool partials are not assistant text.
type Observation struct {
	State       State
	Records     []Record
	OutputAfter int64
}

// Observe reads a batch after an original history position. The caller advances
// only through returned records; a full batch is not a complete live frontier.
func (e *Engine) Observe(after int64) (Observation, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	records, err := e.Store.historyAfter(e.Session.ID, after, 256)
	return Observation{State: e.stateLocked(), Records: records, OutputAfter: e.outputAfter}, err
}

func (e *Engine) saveAnswer(run, kind string, answer Message) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	err := e.Store.Append(e.Session.ID, run, kind, answer)
	// Observation cannot see both a committed answer and its live preview.
	e.outputAfter = 0
	return err
}
