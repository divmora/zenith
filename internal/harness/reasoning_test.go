package harness

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/divmora/zenith/internal/prompt"
	"github.com/divmora/zenith/pkg/llm"
	"github.com/divmora/zenith/pkg/llm/llmtest"
	"github.com/divmora/zenith/pkg/protocol"
)

// signingModel signs its reasoning like Claude: the signature covers the
// system prompt, the tools and every earlier message, and a request with
// reasoning from a different conversation is rejected (issue #56).
type signingModel struct {
	llm.Client
	replayed int // signed blocks that came back and were valid
}

func signature(system string, tools []llm.Tool, before []llm.Message) string {
	msgs := append([]llm.Message(nil), before...)
	for i := range msgs {
		msgs[i].Reasoning = nil // earlier reasoning may be left out
	}
	b, err := json.Marshal([]any{system, tools, msgs})
	if err != nil {
		panic(err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func (s *signingModel) Chat(ctx context.Context, req *llm.Request, h llm.EventHandler) (*llm.Response, error) {
	for i, m := range req.Messages {
		for _, r := range m.Reasoning {
			if r.Signature != signature(req.System, req.Tools, req.Messages[:i]) {
				return nil, fmt.Errorf("ValidationException: messages.%d.content.0: Invalid `signature` in `thinking` block", i)
			}
			s.replayed++
		}
	}
	resp, err := s.Client.Chat(ctx, req, h)
	if err != nil || req.System == prompt.SummarySystem {
		return resp, err
	}
	resp.Message.Reasoning = []llm.Reasoning{{
		Provider: "bedrock", Text: "Let me think.", Signature: signature(req.System, req.Tools, req.Messages),
	}}
	return resp, nil
}

func TestSignedReasoningAcrossPlanApproval(t *testing.T) {
	dir := repo(t)
	var events []protocol.Event
	run := func(mod func(*Config), steps ...llmtest.Step) (*protocol.Result, *signingModel) {
		t.Helper()
		model := &signingModel{Client: llmtest.New(steps...)}
		cfg := config(t, dir, model, &events)
		mod(&cfg)
		res, err := Run(context.Background(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		if model.replayed == 0 {
			t.Error("reasoning from the same conversation should be sent back")
		}
		return res, model
	}
	read := func() llmtest.Step { return llmtest.Call("r", "read_file", map[string]any{"path": "README.md"}) }

	cpPath := t.TempDir() + "/cp.json"
	res, _ := run(func(c *Config) { c.PlanFirst = true; c.CheckpointPath = cpPath }, read(), propose("v1"))
	if res.Status != protocol.StatusAwaitingApproval {
		t.Fatalf("plan: %+v", res)
	}

	// Feedback, in a sandbox whose system prompt differs.
	cp, err := LoadCheckpoint(cpPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(cp.Messages[1].Reasoning) == 0 {
		t.Fatal("the checkpoint should hold signed reasoning")
	}
	res, _ = run(func(c *Config) {
		c.Resume, c.Feedback, c.CheckpointPath = cp, "Smaller.", cpPath
		c.Persona = &protocol.Persona{Name: "other", Title: "Other", Instructions: "Be brief."}
	}, read(), propose("v2"))
	if res.Status != protocol.StatusAwaitingApproval || res.Plan != "v2" {
		t.Fatalf("feedback: %+v", res)
	}

	if cp, err = LoadCheckpoint(cpPath); err != nil {
		t.Fatal(err)
	}
	res, _ = run(func(c *Config) { c.Resume, c.Approve = cp, true },
		llmtest.Call("w", "write_file", map[string]any{"path": "calc.txt", "content": "x\n"}), finish("Done.", true))
	if res.Status != protocol.StatusDone || res.CommitSHA == "" {
		t.Fatalf("approve: %+v", res)
	}
}

func TestSignedReasoningAcrossCompaction(t *testing.T) {
	for name, tc := range map[string]struct {
		window int
		repo   func(*testing.T) string
		step   func(id string) llmtest.Step
	}{
		"elided outputs": {12_000, bigRepo, readBig},
		"summary": {1, repo, func(id string) llmtest.Step {
			return llmtest.Call(id, "list_files", map[string]any{})
		}},
	} {
		t.Run(name, func(t *testing.T) {
			var steps []llmtest.Step
			for i := range 8 {
				steps = append(steps, tc.step(string(rune('a'+i))))
			}
			steps = append(steps, finish("ok", true))
			model := &signingModel{Client: &summarizer{Client: llmtest.New(steps...)}}
			var events []protocol.Event
			cfg := config(t, tc.repo(t), model, &events)
			cfg.ContextTokens = tc.window
			res, err := Run(context.Background(), cfg)
			if err != nil || res.Status != protocol.StatusDone {
				t.Fatalf("res=%+v err=%v", res, err)
			}
			if res.Compactions == 0 || model.replayed == 0 {
				t.Errorf("compactions=%d, reasoning sent back=%d; want both", res.Compactions, model.replayed)
			}
		})
	}
}
