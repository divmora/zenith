package harness

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/divmora/zenith/pkg/llm"
	"github.com/divmora/zenith/pkg/llm/llmtest"
	"github.com/divmora/zenith/pkg/protocol"
)

// withUsage gives a scripted step token usage and, optionally, the model
// that answered.
func withUsage(s llmtest.Step, client string, in, out int) llmtest.Step {
	resp := *s.Response
	resp.Usage = llm.Usage{InputTokens: in, OutputTokens: out}
	resp.Client = client
	s.Response = &resp
	return s
}

func TestRunReportsCost(t *testing.T) {
	dir := repo(t)
	model := llmtest.New(
		withUsage(llmtest.Call("1", "list_files", map[string]any{}), "", 1_000_000, 100_000),
		withUsage(finish("Nothing to do.", true), "", 500_000, 0),
	)
	var events []protocol.Event
	cfg := config(t, dir, model, &events)
	cfg.NoVerify = true
	cfg.Prices = map[string]llm.Price{"fake:model": {Input: 2, CachedInput: 2, CacheWrite: 2, Output: 10}}
	cfg.Currency = "eur"
	res, err := Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	// 1.5M input at 2 + 0.1M output at 10.
	if res.Usage.Cost == nil || *res.Usage.Cost != 4 || res.Usage.Currency != "EUR" {
		t.Fatalf("usage = %+v", res.Usage)
	}
	if len(res.Usage.Models) != 0 {
		t.Errorf("one model needs no breakdown: %+v", res.Usage.Models)
	}
	if got := res.Usage.CostString(); got != "4 EUR" {
		t.Errorf("cost string = %q", got)
	}
	var usage []*protocol.Usage
	for _, e := range events {
		if e.Type == protocol.EventUsage {
			usage = append(usage, e.Usage)
		}
	}
	if len(usage) != 2 || usage[0].Cost == nil || *usage[0].Cost != 3 {
		t.Errorf("usage events = %+v", usage)
	}
}

func TestRunCostByModelAndMissingPrice(t *testing.T) {
	dir := repo(t)
	model := llmtest.New(
		withUsage(llmtest.Call("1", "list_files", map[string]any{}), "a:one", 1_000_000, 0),
		withUsage(finish("Nothing to do.", true), "b:two", 1_000_000, 0),
	)
	var events []protocol.Event
	cfg := config(t, dir, model, &events)
	cfg.NoVerify = true
	cfg.Prices = map[string]llm.Price{"a:one": {Input: 1}}
	res, err := Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if res.Usage.Cost != nil {
		t.Errorf("total cost reported although b:two has no price: %v", *res.Usage.Cost)
	}
	m := res.Usage.Models
	if len(m) != 2 || m[0].Model != "a:one" || m[0].Cost == nil || *m[0].Cost != 1 || m[1].Model != "b:two" || m[1].Cost != nil || m[1].ModelCalls != 1 {
		t.Errorf("models = %+v", m)
	}
	if !strings.Contains(strings.Join(res.Warnings, "\n"), "no price for b:two") {
		t.Errorf("warnings = %v", res.Warnings)
	}
}

func TestRunMaxCost(t *testing.T) {
	dir := repo(t)
	model := llmtest.New(
		withUsage(llmtest.Call("1", "list_files", map[string]any{}), "", 2_000_000, 0),
		withUsage(llmtest.Call("2", "list_files", map[string]any{}), "", 2_000_000, 0),
		withUsage(finish("never reached", true), "", 0, 0),
	)
	var events []protocol.Event
	cfg := config(t, dir, model, &events)
	cfg.NoVerify = true
	cfg.Prices = map[string]llm.Price{"": {Input: 1}}
	cfg.MaxCost = 3.5
	res, err := Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != protocol.StatusBudgetExceeded || res.Error != "cost limit reached (4 of 3.5 USD)" || res.Steps != 2 {
		t.Errorf("status %s, error %q, steps %d", res.Status, res.Error, res.Steps)
	}
	if res.Limits.MaxCost != 3.5 || res.Status.ExitCode() != protocol.ExitBudgetExceeded {
		t.Errorf("limits = %+v", res.Limits)
	}
}

func TestRunMaxCostNeedsPrices(t *testing.T) {
	dir := repo(t)
	var events []protocol.Event
	cfg := config(t, dir, llmtest.New(), &events)
	cfg.ModelSpec = "fake:model,other:m"
	cfg.Prices = map[string]llm.Price{"fake:model": {Input: 1}}
	cfg.MaxCost = 1
	_, err := Run(context.Background(), cfg)
	var se *SetupError
	if !errors.As(err, &se) || !strings.Contains(err.Error(), "none for other:m") {
		t.Errorf("err = %v", err)
	}
}

func TestSetupCostFromCheckpoint(t *testing.T) {
	price := llm.Price{Input: 1, Output: 1}
	one := 1.0
	// A checkpoint from before per-model usage: priced now.
	r := &runner{cfg: Config{Model: llmtest.New(), ModelSpec: "Fake:model", Prices: map[string]llm.Price{"fake:model": price}}}
	cp := &protocol.Checkpoint{Model: "fake:model", Usage: protocol.Usage{InputTokens: 500_000, OutputTokens: 500_000, ModelCalls: 2}}
	if err := r.setupCost(cp); err != nil {
		t.Fatal(err)
	}
	if c, ok := r.cost(); !ok || c != 1 || r.currency != "USD" {
		t.Errorf("cost = %v %v %s", c, ok, r.currency)
	}

	// Saved costs keep their price and currency; a new model adds to them.
	cp = &protocol.Checkpoint{Model: "a:x", Usage: protocol.Usage{ModelCalls: 1, Currency: "EUR",
		Models: []protocol.ModelUsage{{Model: "a:x", ModelCalls: 1, InputTokens: 10, Cost: &one}}}}
	r = &runner{cfg: Config{Model: llmtest.New(), ModelSpec: "b:y", Prices: map[string]llm.Price{"b:y": price}, MaxCost: 5}}
	if err := r.setupCost(cp); err != nil {
		t.Fatal(err)
	}
	r.addUsage(&llm.Response{Client: "b:y", Usage: llm.Usage{InputTokens: 1_000_000}})
	u := r.usageSnapshot(true)
	if u.Cost == nil || *u.Cost != 2 || u.Currency != "EUR" || len(u.Models) != 2 || u.ModelCalls != 1 {
		t.Errorf("usage = %+v", u)
	}
	if *cp.Usage.Models[0].Cost != 1 {
		t.Error("the checkpoint's usage was changed")
	}

	// Another currency than the checkpoint's is refused.
	r = &runner{cfg: Config{Model: llmtest.New(), Currency: "usd"}}
	if err := r.setupCost(cp); err == nil || !strings.Contains(err.Error(), "in EUR") {
		t.Errorf("currency mismatch: %v", err)
	}
	// --max-cost with earlier calls that have no price.
	cp = &protocol.Checkpoint{Model: "a:x", Usage: protocol.Usage{ModelCalls: 1, InputTokens: 1}}
	r = &runner{cfg: Config{Model: llmtest.New(), ModelSpec: "b:y", Prices: map[string]llm.Price{"b:y": price}, MaxCost: 5}}
	if err := r.setupCost(cp); err == nil || !strings.Contains(err.Error(), "a:x (earlier calls)") {
		t.Errorf("unpriced history: %v", err)
	}
}
