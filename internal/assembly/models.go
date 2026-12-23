package assembly

import (
	"errors"
	"fmt"
	"net/http"
	"os"

	"github.com/kybernata/ky/asset"
	"github.com/kybernata/ky/config"
	"github.com/kybernata/ky/internal/harness"
)

// modelCatalog is the engine's ModelSource: it resolves pairs offline from the
// asset-resolved catalog, by the same rules launch resolution applies, minus
// this invocation's command line. A switch re-derives request sizes from the
// file and the selected definition because CLI overrides are launch-scoped
// (engineering/decisions/0003-re-derive-budgets-on-switch-keep-cli-overrides-launch-scoped.md); the engine carries the
// owner's compaction-disabled preference separately, and nothing here offers a
// fallback.
//
// The catalog is re-read on every call, so a mid-session edit to models.yaml
// is honored at the next switch the same way the next invocation honors it.
type modelCatalog struct {
	resolver  *asset.Resolver
	settings  config.Settings // file values only, never this launch's flags
	baseURL   string          // launch-resolved direct route, retained on a direct switch
	keyEnv    string
	userAgent string
	client    *http.Client
}

// Choices lists the offline catalog for pickers. A catalog that will not load
// is not replaced by an invented list; Select reports the same failure when a
// switch is actually attempted.
func (m modelCatalog) Choices() []harness.ModelChoice {
	models, err := config.LoadModels(m.resolver)
	if err != nil {
		return nil
	}
	choices := []harness.ModelChoice{}
	for _, info := range models.List() {
		choices = append(choices, harness.ModelChoice{
			Provider:            info.Provider,
			ProviderDisplayName: info.ProviderDisplayName,
			Model:               info.Model,
			ModelDisplayName:    info.ModelDisplayName,
			Supported:           info.Supported,
			Limits:              harness.ModelLimits{ContextWindow: info.Limits.ContextWindow, MaxOutput: info.Limits.MaxOutput},
			Defaults: harness.ModelDefaults{
				MaxOutput:      info.Defaults.MaxOutput,
				CompactReserve: info.Defaults.CompactReserve,
				CompactRecent:  info.Defaults.CompactRecent,
				CompactOutput:  info.Defaults.CompactOutput,
			},
			Origin: harness.ModelOrigin{Source: info.Origin.Source, Path: info.Origin.Path},
		})
	}
	return choices
}

// Select validates and builds one replacement pair, offline.
func (m modelCatalog) Select(provider, model string) (harness.ModelSelection, error) {
	if provider == "" {
		if m.baseURL == "" {
			return harness.ModelSelection{}, errors.New("no API prefix was resolved for this execution; the direct route cannot switch")
		}
		// A direct route names its IDs: it inherits no display label and no
		// capacity from a lookalike catalog entry, exactly as at launch.
		return m.build("", m.baseURL, m.keyEnv, model, "", "", m.settings.ModelBudgets[model], 0)
	}
	models, err := config.LoadModels(m.resolver)
	if err != nil {
		return harness.ModelSelection{}, err
	}
	p, d, err := models.Resolve(provider, model)
	if err != nil {
		return harness.ModelSelection{}, err
	}
	// A definition names its own credential source, and the launch policy for a
	// named-but-absent source is an error before any request. A switch is no
	// place to become more permissive than that.
	if p.Auth.Env != "" && os.Getenv(p.Auth.Env) == "" {
		return harness.ModelSelection{}, fmt.Errorf("provider %q: API-key environment variable %q is empty or unset", provider, p.Auth.Env)
	}
	budget := config.ModelBudget{ContextWindow: d.Limits.ContextWindow, MaxOutput: d.Defaults.MaxOutput, CompactReserve: d.Defaults.CompactReserve, CompactRecent: d.Defaults.CompactRecent, CompactOutput: d.Defaults.CompactOutput}
	return m.build(provider, p.BaseURL, p.Auth.Env, model, p.DisplayName, d.DisplayName, budget, d.Limits.MaxOutput)
}

// build applies the launch resolution rules minus the command line: the
// ordinary file max_output, the selected entry's declared default over it,
// declared capacity as a guardrail rather than a clamp, and zero-valued
// compaction fields left to the engine's existing defaulting policy.
func (m modelCatalog) build(name, baseURL, keyEnv, model, providerLabel, modelLabel string, budget config.ModelBudget, capacity int) (harness.ModelSelection, error) {
	maxOutput := m.settings.MaxOutput
	if budget.MaxOutput != nil {
		maxOutput = *budget.MaxOutput
	}
	options := harness.CompactionOptions{Window: budget.ContextWindow, Reserve: budget.CompactReserve, KeepRecent: budget.CompactRecent, SummaryOutput: budget.CompactOutput}
	if err := options.Validate(); err != nil {
		return harness.ModelSelection{}, fmt.Errorf("provider %q model %q: %w", name, model, err)
	}
	if capacity > 0 && (maxOutput > capacity || options.SummaryTokens() > capacity) {
		return harness.ModelSelection{}, fmt.Errorf("provider %q model %q: max-output/compact-output exceeds declared limits.max_output (%d)", name, model, capacity)
	}
	return harness.ModelSelection{
		Provider: harness.Provider{
			Name: name, BaseURL: baseURL, Model: model,
			DisplayName: providerLabel, ModelDisplayName: modelLabel,
			APIKey: os.Getenv(keyEnv), MaxTokens: maxOutput,
			Client: m.client, UserAgent: m.userAgent,
		},
		Compaction: options,
	}, nil
}
