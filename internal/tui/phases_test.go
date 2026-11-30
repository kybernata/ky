package tui

import (
	"testing"
	"time"

	"github.com/kybernata/ky/internal/harness"
)

// TestActivityFirstLabelAdoptsImmediately pins the run-start rule: the first
// label of a run is shown at once, because there is nothing displayed that a
// hold could protect.
func TestActivityFirstLabelAdoptsImmediately(t *testing.T) {
	t0 := time.Unix(0, 0)
	m := &model{state: harness.State{Active: true, RunID: "r1", Phase: harness.PhasePreparing}}
	m.advancePhase(t0)
	if got := m.activity(); got != "Preparing" {
		t.Fatalf("run start activity = %q, want Preparing", got)
	}
}

// TestActivityHoldSuppressesBlinks pins the anti-strobe rule that motivated
// the smoothing: a tool that starts and finishes inside the hold never
// reaches the row, and a phase that holds takes it.
func TestActivityHoldSuppressesBlinks(t *testing.T) {
	t0 := time.Unix(0, 0)
	m := &model{state: harness.State{Active: true, RunID: "r1", Phase: harness.PhaseWriting}}
	m.advancePhase(t0)
	if got := m.activity(); got != "Writing" {
		t.Fatalf("baseline = %q", got)
	}

	// A bash run that begins and ends inside the hold: never displayed.
	m.state.Tool, m.state.Phase = "bash", harness.PhaseRunning
	m.advancePhase(t0.Add(100 * time.Millisecond))
	if got := m.activity(); got != "Writing" {
		t.Fatalf("blink-fast tool flashed into the row: %q", got)
	}
	m.state.Tool, m.state.Phase = "", harness.PhaseWriting
	m.advancePhase(t0.Add(200 * time.Millisecond))
	if got := m.activity(); got != "Writing" {
		t.Fatalf("abandoned candidate leaked: %q", got)
	}

	// A tool that holds past the window takes the row when it is adopted.
	m.state.Tool, m.state.Phase = "bash", harness.PhaseRunning
	m.advancePhase(t0.Add(300 * time.Millisecond))
	if got := m.activity(); got != "Writing" {
		t.Fatalf("tool displayed before its hold expired: %q", got)
	}
	m.advancePhase(t0.Add(300*time.Millisecond + phaseHold))
	if got := m.activity(); got != "bash" {
		t.Fatalf("held tool never displayed: %q", got)
	}
}

// TestActivityNewRunReanchors pins that the candidate bookkeeping belongs to
// one run: a new run adopts immediately rather than resuming an old hold.
func TestActivityNewRunReanchors(t *testing.T) {
	t0 := time.Unix(0, 0)
	m := &model{state: harness.State{Active: true, RunID: "r1", Phase: harness.PhaseWriting}}
	m.advancePhase(t0)
	m.state = harness.State{Active: true, RunID: "r2", Phase: harness.PhaseWaiting}
	m.advancePhase(t0.Add(time.Millisecond))
	if got := m.activity(); got != "Waiting" {
		t.Fatalf("new run activity = %q, want Waiting immediately", got)
	}
}

// TestActivityIdleResets keeps finished runs from leaving a stale candidate.
func TestActivityIdleResets(t *testing.T) {
	m := &model{state: harness.State{Active: true, RunID: "r1", Phase: harness.PhaseThinking}}
	m.advancePhase(time.Unix(0, 0))
	m.state = harness.State{}
	m.advancePhase(time.Unix(1, 0))
	if m.phaseShown != "" || m.phaseTry != "" || m.phaseRun != "" {
		t.Fatalf("idle kept phase state: %+v", m)
	}
}

// TestActivityArgumentTailFollowsTheLabel pins the detail rule: the argument
// tail belongs to the tool only while the tool name is what is displayed.
func TestActivityArgumentTailFollowsTheLabel(t *testing.T) {
	g := &toolGroup{key: "g1"}
	c := &toolCall{run: "r1", id: "b1", name: "bash", args: `{"command":"npm test"}`, started: true, group: g}
	g.tools = append(g.tools, c)
	m := &model{
		width: 60,
		state: harness.State{Active: true, RunID: "r1", Phase: harness.PhaseRunning, Tool: "bash"},
		doc:   &document{groups: []*toolGroup{g}},
	}
	m.phaseShown = "bash"
	if got := m.activity(); got != "bash · npm test" {
		t.Fatalf("displayed tool detail = %q", got)
	}
	// A held-over label must not borrow the just-started tool's command.
	m.phaseShown = "Writing"
	if got := m.activity(); got != "Writing" {
		t.Fatalf("stale label carried tool detail: %q", got)
	}
}
