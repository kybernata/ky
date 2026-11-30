package harness

import (
	"errors"
	"fmt"
	"strings"
)

// ModelPair names one provider/model selection. An empty Provider is the
// direct route. It is evidence and display vocabulary, never a request.
type ModelPair struct {
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model"`
}

// Label names the pair for diagnostics: "provider/model", or the bare model
// on the direct route. IDs only; labels live on providers and choices.
func (p ModelPair) Label() string {
	if p.Provider != "" {
		return p.Provider + "/" + p.Model
	}
	return p.Model
}

// ModelLimits are the sizes a catalog entry declares. Zero means unknown,
// never verified, matching the file's own contract.
type ModelLimits struct {
	ContextWindow int `json:"context_window"`
	MaxOutput     int `json:"max_output"`
}

// ModelDefaults are the request preferences a catalog entry declares. A nil
// MaxOutput or a zero size means the field was not declared; the file treats
// zero as "use the default", so zero is never itself a declared preference.
type ModelDefaults struct {
	MaxOutput      *int `json:"max_output,omitempty"`
	CompactReserve int  `json:"compact_reserve"`
	CompactRecent  int  `json:"compact_recent"`
	CompactOutput  int  `json:"compact_output"`
}

// ModelOrigin identifies the file a catalog was read from, so a picker can
// say where an entry came from rather than implying it was verified.
type ModelOrigin struct {
	Source string `json:"source"`
	Path   string `json:"path"`
}

// ModelChoice is one offline catalog entry for a picker, never a request.
// The IDs stay the lookup names; display names are labels only.
type ModelChoice struct {
	Provider            string `json:"provider"`
	ProviderDisplayName string `json:"provider_display_name"`
	Model               string `json:"model"`
	ModelDisplayName    string `json:"model_display_name"`
	// Supported reports whether the declared API/auth combination is
	// implemented. An unsupported entry still lists; applying it refuses.
	Supported bool          `json:"supported"`
	Limits    ModelLimits   `json:"limits"`
	Defaults  ModelDefaults `json:"defaults"`
	Origin    ModelOrigin   `json:"origin"`
	Current   bool          `json:"current,omitempty"`
}

// ModelSelection is one validated replacement pair. Compaction budgets are
// re-derived per selection; the engine carries the owner's compaction
// Disabled preference over whatever the resolver left in that field.
type ModelSelection struct {
	Provider   Provider
	Compaction CompactionOptions
}

// ModelSource resolves pairs offline: no credential is spent, no endpoint is
// contacted, no history is written. An error refuses a switch, and nothing
// here may offer a fallback. Assembly registers the implementation, keeping
// the engine catalog-blind exactly as launch resolution does.
type ModelSource interface {
	// Choices lists catalog entries for pickers, sorted and complete.
	Choices() []ModelChoice
	// Select validates and builds one replacement pair.
	Select(provider, model string) (ModelSelection, error)
}

// ModelSwitch is the journal record for one switch admission or application.
// Phase "pending" is intent that had not applied when written; "applied" is
// the boundary it did apply at. Reason names the acting surface, leaving
// room for a native command family beside the local owner.
type ModelSwitch struct {
	From   ModelPair `json:"from"`
	To     ModelPair `json:"to"`
	Phase  string    `json:"phase"`
	Reason string    `json:"reason"`
}

// SelectOutcome reports what one switch admission did. The empty value
// accompanies an error and makes no claim.
type SelectOutcome string

const (
	// SelectApplied means the pair changed before the call returned.
	SelectApplied SelectOutcome = "applied"
	// SelectPending means the loop was engaged and the switch applies at the
	// next model boundary, exactly where a next_model_boundary message waits.
	SelectPending SelectOutcome = "pending"
	// SelectRefused is a recorded admission decision, never a SelectModel
	// result: local callers see resolver errors instead. The native command
	// receipt reports it so a remote attempt stays inspectable.
	SelectRefused SelectOutcome = "refused"
)

// pendingSelection holds one admitted switch until a boundary applies it.
// Resolution happened at admission and is not repeated: the pair that
// applies is the one the owner saw accepted. Reason names the admitting
// surface so the applied record keeps its native attribution.
type pendingSelection struct {
	target    ModelPair
	selection ModelSelection
	reason    string
}

// SelectModel switches the provider/model pair used for subsequent runs.
// Resolution and validation are offline and precede admission, so a refusal
// changes no state and journals nothing. Admitted while the loop is engaged,
// the switch applies at the next model boundary — the seam where the current
// run settles, never mid-run — so every run's evidence names the pair that
// actually served it. The saved pair changes with the switch, so resume
// continues on the selection; Close drops a pending switch without applying
// it, leaving its admission record as intent that never fired.
func (e *Engine) SelectModel(provider, model string) (SelectOutcome, error) {
	provider, model = strings.TrimSpace(provider), strings.TrimSpace(model)
	if model == "" {
		return "", ErrInvalid
	}
	if e.ModelSource == nil {
		return "", errors.New("model switching is not configured for this application")
	}
	selection, err := e.ModelSource.Select(provider, model)
	if err != nil {
		return "", err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return "", ErrTarget
	}
	target, options, err := e.prepareSwitchLocked(provider, model, selection)
	if err != nil {
		return "", err
	}
	return e.commitSwitchLocked("", "owner_local", target, selection, options, nil)
}

// prepareSwitchLocked carries the owner's compaction preference — behavior,
// not model capacity — over the re-derived budgets and validates them.
// Called with the engine lock held.
func (e *Engine) prepareSwitchLocked(provider, model string, selection ModelSelection) (ModelPair, CompactionOptions, error) {
	options := selection.Compaction
	options.Disabled = e.compactionOptions.Disabled
	target := ModelPair{Provider: provider, Model: model}
	if err := options.Validate(); err != nil {
		return target, options, fmt.Errorf("switch to %s: %w", target.Label(), err)
	}
	return target, options, nil
}

// commitSwitchLocked admits an already-validated selection: pending evidence
// first when the loop is engaged, immediate application otherwise. A native
// receipt, when supplied, commits inside the same transaction as the evidence
// or the application so admission and its record survive together or not at
// all. Called with the engine lock held.
func (e *Engine) commitSwitchLocked(run, reason string, target ModelPair, selection ModelSelection, options CompactionOptions, receipt *SelectReceipt) (SelectOutcome, error) {
	if e.busy {
		from := ModelPair{Provider: e.Session.Provider, Model: e.Session.Model}
		record := ModelSwitch{From: from, To: target, Phase: "pending", Reason: reason}
		if receipt != nil {
			receipt.Decision = SelectPending
		}
		// Evidence precedes effect: the pending record is what keeps a queued
		// switch inspectable, so failing to capture it refuses the queue.
		if err := e.Store.journalModelSwitch(e.Session.ID, e.run, record, receipt); err != nil {
			return "", err
		}
		e.pendingSwitch = &pendingSelection{target: target, selection: selection, reason: reason}
		return SelectPending, nil
	}
	if receipt != nil {
		receipt.Decision = SelectApplied
	}
	if err := e.applySwitchLocked(run, reason, target, selection, options, receipt); err != nil {
		return "", err
	}
	return SelectApplied, nil
}

// ModelChoices lists the catalog for a picker with the live pair marked.
// Offline like the rest of the seam: no key is read and no request leaves.
func (e *Engine) ModelChoices() []ModelChoice {
	if e.ModelSource == nil {
		return nil
	}
	choices := e.ModelSource.Choices()
	e.mu.Lock()
	pair := ModelPair{Provider: e.Session.Provider, Model: e.Session.Model}
	e.mu.Unlock()
	for i := range choices {
		choices[i].Current = choices[i].Provider == pair.Provider && choices[i].Model == pair.Model
	}
	return choices
}

// DisplayPair is the label/ID pair a footer prints, snapshotted under the
// engine lock so a mid-session switch can never tear label from ID.
type DisplayPair struct {
	ProviderDisplayName string
	ModelDisplayName    string
	Provider            string
	Model               string
}

// DisplayPair reads the live pair once, under the lock. Presentation reads
// the fields directly elsewhere only because they are immutable there.
func (e *Engine) DisplayPair() DisplayPair {
	e.mu.Lock()
	defer e.mu.Unlock()
	return DisplayPair{
		ProviderDisplayName: e.Provider.DisplayName,
		ModelDisplayName:    e.Provider.ModelDisplayName,
		Provider:            e.Session.Provider,
		Model:               e.Session.Model,
	}
}

// applyPendingSwitchLocked applies a switch admitted during engaged work at
// the seam the caller names. A commit failure drops the pending switch and
// reports the error: the previous selection stays fully in effect, and the
// owner can admit the switch again rather than trust a silent retry.
// Called with the engine lock held.
func (e *Engine) applyPendingSwitchLocked(run string) error {
	pending := e.pendingSwitch
	if pending == nil {
		return nil
	}
	e.pendingSwitch = nil
	options := pending.selection.Compaction
	options.Disabled = e.compactionOptions.Disabled
	return e.applySwitchLocked(run, pending.reason, pending.target, pending.selection, options, nil)
}

// applySwitchLocked commits one validated selection. Durable evidence, the
// saved pair and an optional native admission receipt commit atomically
// first; live state follows only after all survive, so a failed switch leaves
// nothing half-applied. Called with the engine lock held, at a boundary the
// caller owns.
func (e *Engine) applySwitchLocked(run, reason string, target ModelPair, selection ModelSelection, options CompactionOptions, receipt *SelectReceipt) error {
	from := ModelPair{Provider: e.Session.Provider, Model: e.Session.Model}
	record := ModelSwitch{From: from, To: target, Phase: "applied", Reason: reason}
	if err := e.Store.applyModelSwitch(e.Session.ID, run, target, record, receipt); err != nil {
		return err
	}
	e.Session.Provider, e.Session.Model = target.Provider, target.Model
	provider := selection.Provider
	provider.SessionID = e.Provider.SessionID
	e.Provider = provider
	// Tool definitions belong to the execution, not the pair: they are
	// re-derived from the same local-or-port plus private set as at launch.
	e.configureToolDefinitions()
	e.configureCompactionLocked(options)
	// The learned pricing ratio is a fact about one endpoint's tokenizer. A
	// different pair may pack bytes differently, so pricing falls back to the
	// ceiling until the new model's own first report lands.
	e.input.forgetEndpoint()
	// The reported figure is the old endpoint's accounting for the view it
	// served; the new pair has reported nothing, so the readout falls back to
	// the ceiling estimate until its first usage report lands.
	e.compaction.LastUsage = nil
	return nil
}

// pendingPairLocked copies the pending switch for a state snapshot, or nil.
// Called with the engine lock held.
func (e *Engine) pendingPairLocked() *ModelPair {
	if e.pendingSwitch == nil {
		return nil
	}
	pair := e.pendingSwitch.target
	return &pair
}
