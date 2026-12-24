package harness

import (
	"fmt"

	"github.com/divmora/zenith/pkg/llm"
	"github.com/divmora/zenith/pkg/protocol"
)

// fallbackContextTokens is assumed for models zenith doesn't know.
const fallbackContextTokens = 128_000

// setupContext settles the context window: the configured one, or the
// smallest among the models, since a fallback model gets the same
// conversation as the first.
func (r *runner) setupContext() {
	r.knownContext = true
	window, source := 0, protocol.ContextTable
	for _, spec := range r.modelSpecs() {
		n, from := fallbackContextTokens, protocol.ContextFallback
		if cfg, err := llm.ParseSpec(spec); err == nil {
			if w, ok := llm.ContextWindow(cfg); ok {
				n, from = w, protocol.ContextTable
			}
		}
		if from == protocol.ContextFallback {
			r.knownContext = false
		}
		if window == 0 || n < window {
			window, source = n, from
		}
	}
	r.modelContext = window
	if r.cfg.ContextTokens > 0 {
		source = protocol.ContextFlag
	} else {
		r.cfg.ContextTokens = window
	}
	r.contextSource = source
}

// compactLimit is the prompt size at which the conversation is compacted.
func (r *runner) compactLimit() int {
	window := r.cfg.ContextTokens
	if r.contextSource == protocol.ContextFlag {
		if r.noCache {
			return window / 2
		}
		return window * 3 / 4
	}
	if r.noCache {
		// Every call pays for the whole history, so a larger window only
		// makes each one dearer.
		return min(window, fallbackContextTokens) / 2
	}
	// Every call counts its whole prompt towards --max-tokens. Filling a 1M
	// window would end the run after a few calls, so spend at most a tenth of
	// what is left on one, but never compact sooner than a 128k window would.
	budget := max((r.cfg.MaxTokens-r.usage.Total())/10, fallbackContextTokens*3/4)
	return min(window*3/4, budget)
}

// minFrequentCompactions keeps short runs from being called frequent.
const minFrequentCompactions = 3

// warnCompactions says, at the end of a run, that the conversation was
// compacted in more than one of every five model calls, and what to change.
func (r *runner) warnCompactions() {
	n, calls := r.contextCompactions, r.result.Steps
	if r.noCache || n < minFrequentCompactions || n*5 <= calls {
		return
	}
	window := r.cfg.ContextTokens
	var advice string
	switch {
	case r.contextSource == protocol.ContextFlag && window < r.modelContext && r.knownContext:
		advice = fmt.Sprintf("the model takes %d, so raise --context-tokens or leave it out", r.modelContext)
	case r.contextSource == protocol.ContextFlag && r.knownContext:
		advice = "the model takes no more, so a narrower task or a model with a larger window would help"
	case r.contextSource == protocol.ContextFlag:
		advice = "raise --context-tokens if the model supports more"
	case r.contextSource == protocol.ContextFallback:
		advice = "that is the default for models zenith doesn't know; pass --context-tokens if the model supports more"
	case r.budgetCompaction:
		advice = "it was compacted early to stay within --max-tokens; raise that, or set --context-tokens"
	default:
		advice = "that is all the model takes, so a narrower task or a model with a larger window would help"
	}
	r.warn(fmt.Sprintf("the conversation was compacted before %d of %d model calls in the %s phase, which costs extra tokens and loses detail; the context window in use is %d tokens: %s",
		n, calls, r.phase, window, advice))
}
