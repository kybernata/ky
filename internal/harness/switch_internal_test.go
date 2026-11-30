package harness

import "testing"

// This file is in-package because the pricing state it asserts (inputAccounting)
// is deliberately internal: the ratio is an implementation detail of the gate,
// not part of any wire contract, and observable-behavior tests for it would
// have to reverse-engineer byte arithmetic instead of checking the reset.

// internalSource resolves every pair to an unreachable direct route, which is
// all SelectModel needs: resolution is offline and this test never sends.
type internalSource struct{}

func (internalSource) Choices() []ModelChoice { return nil }

func (internalSource) Select(provider, model string) (ModelSelection, error) {
	return ModelSelection{Provider: Provider{Name: provider, BaseURL: "https://provider.invalid", Model: model}}, nil
}

// TestSwitchForgetsEndpointPricing pins the accounting half of a switch: the
// learned ratio is a fact about one endpoint's tokenizer, so applying a new
// pair restarts pricing from the ceiling until the new model reports usage.
func TestSwitchForgetsEndpointPricing(t *testing.T) {
	store, err := OpenStore(t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	session, err := store.Create(t.TempDir(), "start-model")
	if err != nil {
		t.Fatal(err)
	}
	engine, err := NewEngine(store, Provider{BaseURL: "https://provider.invalid", Model: "start-model"}, session)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = engine.Close() }()
	// Teach the endpoint a measured base and a dense ratio.
	engine.input.pending = 4000
	engine.input.report(1000)
	if got := engine.input.tokensFor(4000); got != 1000 {
		t.Fatalf("measured pricing = %d; want 1000", got)
	}
	engine.ModelSource = internalSource{}
	if outcome, err := engine.SelectModel("acme", "next-model"); err != nil || outcome != SelectApplied {
		t.Fatalf("switch: outcome=%q err=%v", outcome, err)
	}
	// The same view is priced at the ceiling again: no measured base, no
	// borrowed ratio from the previous endpoint.
	if got := engine.input.tokensFor(4000); got != 4000 {
		t.Fatalf("post-switch pricing = %d; want the 4000-byte ceiling", got)
	}
	// A later report from the new pair starts re-learning from zero.
	engine.input.pending = 6000
	engine.input.report(2000)
	if got := engine.input.tokensFor(6000); got != 2000 {
		t.Fatalf("re-learned pricing = %d; want 2000", got)
	}
}
