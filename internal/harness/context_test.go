package harness

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/divmora/zenith/pkg/llm/llmtest"
	"github.com/divmora/zenith/pkg/protocol"
)

func TestContextWindowInUse(t *testing.T) {
	for _, tt := range []struct {
		name, spec string
		flag, want int
		source     protocol.ContextSource
	}{
		{"known model", "anthropic:claude-opus-5-6", 0, 1_000_000, protocol.ContextTable},
		{"flag wins", "anthropic:claude-opus-5-6", 50_000, 50_000, protocol.ContextFlag},
		{"unknown model", "ollama:qwen3-coder:30b", 0, 128_000, protocol.ContextFallback},
		{"smallest of the fallbacks", "anthropic:claude-opus-5-6,anthropic:claude-haiku-4-5", 0, 200_000, protocol.ContextTable},
		{"an unknown fallback counts as 128k", "anthropic:claude-opus-5-6,ollama:x", 0, 128_000, protocol.ContextFallback},
		{"a known model below the default", "bedrock:qwen.qwen3-32b-v1:0,ollama:x", 0, 32_768, protocol.ContextTable},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var events []protocol.Event
			cfg := config(t, repo(t), llmtest.New(finish("nothing to do", true)), &events)
			cfg.ModelSpec, cfg.ContextTokens, cfg.NoVerify = tt.spec, tt.flag, true
			res, err := Run(context.Background(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			if task := events[0].Task; task.ContextTokens != tt.want || task.ContextSource != tt.source {
				t.Errorf("task_started: %d from %s, want %d from %s", task.ContextTokens, task.ContextSource, tt.want, tt.source)
			}
			if l := res.Limits; l.ContextTokens != tt.want || l.ContextSource != tt.source {
				t.Errorf("limits: %d from %s", l.ContextTokens, l.ContextSource)
			}
		})
	}
}

func TestCompactLimit(t *testing.T) {
	for _, tt := range []struct {
		name                    string
		window, maxTokens, used int
		source                  protocol.ContextSource
		noCache                 bool
		want                    int
	}{
		{"75% of the window", 256_000, 5_000_000, 0, protocol.ContextTable, false, 192_000},
		{"a tenth of the token budget", 1_000_000, 5_000_000, 0, protocol.ContextTable, false, 500_000},
		{"a tenth of what is left", 1_000_000, 5_000_000, 3_000_000, protocol.ContextTable, false, 200_000},
		{"never sooner than a 128k window", 1_000_000, 5_000_000, 4_900_000, protocol.ContextTable, false, 96_000},
		{"a small window stays small", 32_768, 5_000_000, 4_900_000, protocol.ContextTable, false, 24_576},
		{"the flag ignores the budget", 1_000_000, 5_000_000, 4_900_000, protocol.ContextFlag, false, 750_000},
		{"no caching, large window", 1_000_000, 5_000_000, 0, protocol.ContextTable, true, 64_000},
		{"no caching, flag", 400_000, 5_000_000, 0, protocol.ContextFlag, true, 200_000},
	} {
		r := &runner{cfg: Config{ContextTokens: tt.window, MaxTokens: tt.maxTokens}, contextSource: tt.source, noCache: tt.noCache}
		r.usage.InputTokens = tt.used
		if got := r.compactLimit(); got != tt.want {
			t.Errorf("%s: %d, want %d", tt.name, got, tt.want)
		}
	}
}

func TestFrequentCompactionWarning(t *testing.T) {
	for _, tt := range []struct {
		name         string
		r            runner
		compactions  int
		calls        int
		want, refuse string
	}{
		{"flag, larger window known", runner{contextSource: protocol.ContextFlag, modelContext: 1_000_000, knownContext: true}, 17, 29, "the model takes 1000000", ""},
		{"flag at the model's window", runner{contextSource: protocol.ContextFlag, modelContext: 50_000, knownContext: true}, 17, 29, "takes no more", "raise"},
		{"flag, unknown model", runner{contextSource: protocol.ContextFlag, modelContext: 128_000}, 17, 29, "raise --context-tokens if the model supports more", ""},
		{"fallback", runner{contextSource: protocol.ContextFallback, modelContext: 128_000}, 17, 29, "pass --context-tokens if the model supports more", ""},
		{"table", runner{contextSource: protocol.ContextTable, knownContext: true}, 17, 29, "all the model takes", "raise"},
		{"token budget", runner{contextSource: protocol.ContextTable, knownContext: true, budgetCompaction: true}, 17, 29, "--max-tokens", ""},
		{"one in five is fine", runner{contextSource: protocol.ContextFallback}, 6, 30, "", ""},
		{"short run", runner{contextSource: protocol.ContextFallback}, 2, 4, "", ""},
		{"no caching trims on purpose", runner{contextSource: protocol.ContextFallback, noCache: true}, 17, 29, "", ""},
	} {
		r := tt.r
		r.cfg.ContextTokens, r.phase = 50_000, protocol.PhasePlan
		r.contextCompactions, r.result.Steps = tt.compactions, tt.calls
		r.warnCompactions()
		got := strings.Join(r.result.Warnings, "\n")
		if (tt.want == "") != (got == "") || !strings.Contains(got, tt.want) || tt.refuse != "" && strings.Contains(got, tt.refuse) {
			t.Errorf("%s: warning %q", tt.name, got)
		}
	}
}

// A plan that is compacted, then approved: usage counts both phases, and
// each invocation warns about its own.
func TestCompactionsByPhase(t *testing.T) {
	dir := bigRepo(t)
	cp := filepath.Join(t.TempDir(), "cp.json")
	reads := func(last llmtest.Step) *llmtest.Client {
		var steps []llmtest.Step
		for i := 0; i < 10; i++ {
			s := readBig(string(rune('a' + i)))
			steps = append(steps, s)
		}
		return llmtest.New(append(steps, last)...)
	}
	var events []protocol.Event
	cfg := config(t, dir, reads(llmtest.Call("p", "propose_plan", map[string]any{"plan": "Do it"})), &events)
	cfg.PlanFirst, cfg.CheckpointPath, cfg.ContextTokens = true, cp, 12_000
	res, err := Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	planned := res.Usage.Compactions[protocol.PhasePlan]
	if planned == 0 || planned != res.Compactions || len(res.Usage.Compactions) != 1 {
		t.Fatalf("plan: usage %v, compactions %d", res.Usage.Compactions, res.Compactions)
	}
	if !strings.Contains(strings.Join(res.Warnings, "\n"), "in the plan phase") {
		t.Errorf("warnings = %q", res.Warnings)
	}
	if last := events[len(events)-1]; last.Type != protocol.EventTaskFinished {
		t.Errorf("last event is %s", last.Type)
	}

	saved, err := LoadCheckpoint(cp)
	if err != nil {
		t.Fatal(err)
	}
	cfg = config(t, dir, reads(finish("done", true)), &events)
	cfg.Resume, cfg.Approve, cfg.ContextTokens, cfg.NoVerify = saved, true, 12_000, true
	res, err = Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	u := res.Usage.Compactions
	if u[protocol.PhasePlan] != planned || u[protocol.PhaseExecute] != res.Compactions || res.Compactions == 0 {
		t.Errorf("after resume: usage %v, plan was %d, compactions %d", u, planned, res.Compactions)
	}
	if saved.Usage.Compactions[protocol.PhaseExecute] != 0 {
		t.Error("the run changed the checkpoint's counts")
	}
}
