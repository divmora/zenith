package harness

import (
	"fmt"
	"maps"
	"math"
	"strconv"
	"strings"

	"github.com/divmora/zenith/pkg/llm"
	"github.com/divmora/zenith/pkg/protocol"
)

const defaultCurrency = "USD"

// price returns the price of a model (provider:model), or the default
// price (key "") when it has none of its own.
func (r *runner) price(model string) (llm.Price, bool) {
	if p, ok := r.cfg.Prices[model]; ok {
		return p, true
	}
	p, ok := r.cfg.Prices[""]
	return p, ok
}

// setupCost loads the per-model usage of a checkpoint, settles the
// currency, and checks that --max-cost can be enforced.
func (r *runner) setupCost(cp *protocol.Checkpoint) error {
	r.currency = strings.ToUpper(strings.TrimSpace(r.cfg.Currency))
	if cp != nil {
		saved := cp.Usage.Models
		if len(saved) == 0 && cp.Usage.ModelCalls > 0 {
			// Older checkpoint: everything so far came from its model.
			saved = []protocol.ModelUsage{{
				Model: specName(strings.Split(cp.Model, ",")[0]), InputTokens: cp.Usage.InputTokens,
				OutputTokens: cp.Usage.OutputTokens, CachedInputTokens: cp.Usage.CachedInputTokens,
				CacheWriteTokens: cp.Usage.CacheWriteTokens, ModelCalls: cp.Usage.ModelCalls, Cost: cp.Usage.Cost,
			}}
		}
		costed := false
		for _, m := range saved {
			if m.Cost != nil {
				c := *m.Cost
				m.Cost = &c
				costed = true
			} else if p, ok := r.price(m.Model); ok {
				// Not priced when it ran: price it now.
				c := p.Cost(llm.Usage{InputTokens: m.InputTokens, OutputTokens: m.OutputTokens,
					CachedInputTokens: m.CachedInputTokens, CacheWriteTokens: m.CacheWriteTokens})
				m.Cost = &c
			}
			r.models = append(r.models, m)
		}
		if was := strings.ToUpper(cp.Usage.Currency); costed && was != "" {
			if r.currency != "" && r.currency != was {
				return fmt.Errorf("the checkpoint's costs are in %s, not %s; resume with --price-currency %s and prices in %s", was, r.currency, was, was)
			}
			r.currency = was
		}
	}
	if r.currency == "" {
		r.currency = defaultCurrency
	}
	if r.cfg.MaxCost > 0 {
		var missing []string
		for _, spec := range r.modelSpecs() {
			if _, ok := r.price(spec); !ok {
				missing = append(missing, spec)
			}
		}
		for _, m := range r.models {
			if m.Cost == nil {
				missing = append(missing, m.Model+" (earlier calls)")
			}
		}
		if len(missing) > 0 {
			return fmt.Errorf("max cost needs a price for every model; none for %s", strings.Join(missing, ", "))
		}
	}
	return nil
}

// modelSpecs are the configured models, in provider:model form.
func (r *runner) modelSpecs() []string {
	if strings.TrimSpace(r.cfg.ModelSpec) == "" {
		return []string{r.cfg.Model.Name()}
	}
	var out []string
	for _, s := range strings.Split(r.cfg.ModelSpec, ",") {
		out = append(out, specName(s))
	}
	return out
}

// specName normalises a provider:model spec the way clients name
// themselves.
func specName(s string) string {
	if c, err := llm.ParseSpec(s); err == nil {
		return c.String()
	}
	return strings.TrimSpace(s)
}

// addUsage records one model call: totals, the answering model's share
// and its cost, then emits a usage event.
func (r *runner) addUsage(resp *llm.Response) {
	u := resp.Usage
	r.usage.InputTokens += u.InputTokens
	r.usage.OutputTokens += u.OutputTokens
	r.usage.CachedInputTokens += u.CachedInputTokens
	r.usage.CacheWriteTokens += u.CacheWriteTokens
	r.usage.ModelCalls++

	model := firstNonEmpty(resp.Client, r.cfg.Model.Name())
	m := r.modelUsage(model)
	m.InputTokens += u.InputTokens
	m.OutputTokens += u.OutputTokens
	m.CachedInputTokens += u.CachedInputTokens
	m.CacheWriteTokens += u.CacheWriteTokens
	m.ModelCalls++
	if p, ok := r.price(model); ok && m.Cost != nil {
		*m.Cost += p.Cost(u)
	}
	u2 := r.usageSnapshot(false)
	r.emit(protocol.Event{Type: protocol.EventUsage, Step: r.result.Steps, Usage: &u2})
}

// modelUsage returns the entry of a model, adding it on first use. The
// pointer is valid until the next call.
func (r *runner) modelUsage(model string) *protocol.ModelUsage {
	for i := range r.models {
		if r.models[i].Model == model {
			return &r.models[i]
		}
	}
	m := protocol.ModelUsage{Model: model}
	if _, ok := r.price(model); ok {
		m.Cost = new(float64)
	} else if len(r.cfg.Prices) > 0 {
		r.warn(fmt.Sprintf("no price for %s, so the run's cost is not reported", model))
	}
	r.models = append(r.models, m)
	return &r.models[len(r.models)-1]
}

// cost is the task's cost so far; ok is false when a model used has no
// price, or no prices were given at all.
func (r *runner) cost() (float64, bool) {
	if len(r.models) == 0 {
		return 0, len(r.cfg.Prices) > 0
	}
	total := 0.0
	for _, m := range r.models {
		if m.Cost == nil {
			return 0, false
		}
		total += *m.Cost
	}
	return total, true
}

// overCost stops the run when --max-cost is reached.
func (r *runner) overCost() bool {
	if r.cfg.MaxCost <= 0 {
		return false
	}
	c, ok := r.cost()
	if !ok || c < r.cfg.MaxCost {
		return false
	}
	r.stop(protocol.StatusBudgetExceeded, fmt.Sprintf("cost limit reached (%s of %s %s)",
		formatCost(c), formatCost(r.cfg.MaxCost), r.currency))
	return true
}

func formatCost(c float64) string {
	return strconv.FormatFloat(math.Round(c*1e4)/1e4, 'f', -1, 64)
}

// usageSnapshot is the task's usage with its cost; byModel adds the
// per-model breakdown even when only one model answered.
func (r *runner) usageSnapshot(byModel bool) protocol.Usage {
	u := r.usage
	u.Cost, u.Currency, u.Models = nil, "", nil
	u.Compactions = maps.Clone(u.Compactions)
	if c, ok := r.cost(); ok {
		c = roundCost(c)
		u.Cost, u.Currency = &c, r.currency
	}
	if byModel || len(r.models) > 1 {
		for _, m := range r.models {
			if m.Cost != nil {
				c := roundCost(*m.Cost)
				m.Cost = &c
			}
			if m.Cost != nil {
				u.Currency = r.currency
			}
			u.Models = append(u.Models, m)
		}
	}
	return u
}

func roundCost(c float64) float64 { return math.Round(c*1e6) / 1e6 }
