package harness

// StartProgramStatus starts the foreground renderer's execution-local feed.
// It captures transitions, not sampled state, history, or native receipts.
// Only the foreground renderer consumes it; no terminal I/O runs under mu.
func (e *Engine) StartProgramStatus() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.programStatus = true
	e.programStates = nil
	e.programLast = ""
	state := "idle"
	if e.active || e.busy {
		state = "working"
	} else if e.lastErr != "" || e.compaction.Status == "failed" {
		state = "error"
	}
	e.programStatusLocked(state)
}

// ProgramStatuses drains ordered transitions. Even multiple complete runs
// between renderer frames retain their working/settled pairs.
func (e *Engine) ProgramStatuses() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	states := e.programStates
	e.programStates = nil
	return states
}

// StopProgramStatus detaches capture and returns the final reports plus clear.
// Clear means presentation ended, not that work succeeded or even stopped.
func (e *Engine) StopProgramStatus() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.programStatus {
		return nil
	}
	states := append(e.programStates, "clear")
	e.programStatus, e.programStates, e.programLast = false, nil, ""
	return states
}

func (e *Engine) programStatusLocked(state string) {
	if e.programStatus && state != e.programLast {
		e.programStates = append(e.programStates, state)
		e.programLast = state
	}
}
