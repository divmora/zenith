package main

import (
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"unicode"

	"github.com/divmora/zenith/pkg/llm"
	"github.com/divmora/zenith/pkg/protocol"
)

// progress prints a readable log of the run to stderr.
type progress struct {
	resultPath string // where the result JSON goes, for the publish hint
	mu         sync.Mutex
	w          io.Writer
	streamed   bool // text for the current step was already printed as deltas
	midLine    bool
	reasoning  bool
	reviewing  bool // the start of the current review was printed
	// Reasoning stream state: thinkWrote is set once a word was printed
	// after "(thinking)", thinkSpace while whitespace is pending.
	thinkWrote bool
	thinkSpace bool
}

func (p *progress) printf(format string, a ...any) {
	if p.midLine {
		_, _ = fmt.Fprintln(p.w)
		p.midLine = false
	}
	_, _ = fmt.Fprintf(p.w, format, a...)
}

// delta prints streamed model text as it arrives.
func (p *progress) delta(e llm.Event) {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch e.Type {
	case llm.EventText:
		if p.reasoning {
			_, _ = fmt.Fprintln(p.w)
			p.reasoning = false
		}
		_, _ = io.WriteString(p.w, e.Text)
		p.streamed = true
		p.midLine = !strings.HasSuffix(e.Text, "\n")
	case llm.EventReasoning:
		if !p.reasoning {
			p.printf("  (thinking) ")
			p.reasoning = true
			p.thinkWrote, p.thinkSpace = false, false
		}
		_, _ = io.WriteString(p.w, p.reasoningLine(e.Text))
		p.midLine = true
	}
}

// reasoningLine flattens one streamed reasoning chunk onto the current line.
// Unlike oneLine it keeps the spaces at chunk edges: a run of whitespace
// (newlines included) becomes one space, even when the run spans chunks, and
// whitespace before the first word is dropped.
func (p *progress) reasoningLine(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsSpace(r) {
			p.thinkSpace = true
			continue
		}
		if p.thinkSpace && p.thinkWrote {
			b.WriteByte(' ')
		}
		p.thinkSpace = false
		p.thinkWrote = true
		b.WriteRune(r)
	}
	return b.String()
}

func (p *progress) event(e protocol.Event) {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch e.Type {
	case protocol.EventTaskStarted:
		branch := e.Task.Branch
		if branch == "" {
			branch = "(created after the plan is approved)"
		}
		p.printf("zenith: %s\n", e.Task.Task)
		if e.Task.Persona != "" {
			p.printf("  persona   %s\n", e.Task.Persona)
		}
		p.printf("  workspace %s\n", e.Task.Workspace)
		if e.Task.Worktree != "" {
			p.printf("  worktree  %s\n", e.Task.Worktree)
		}
		p.printf("  base      %s\n", short(e.Task.BaseSHA))
		if e.Phase != protocol.PhaseScan {
			p.printf("  branch    %s\n", branch)
		}
		p.printf("  model     %s\n", e.Task.Model)
		p.printf("  context   %d tokens (%s)\n\n", e.Task.ContextTokens, contextSource(e.Task.ContextSource))
	case protocol.EventModelCallStart:
		p.streamed, p.reasoning = false, false
		if e.Phase == protocol.PhaseReview && !p.reviewing {
			p.reviewing = true
			p.printf("\n── reviewing the change ──\n")
		}
	case protocol.EventAssistantText:
		if !p.streamed {
			p.printf("%s\n", e.Text)
		}
	case protocol.EventToolCall:
		p.printf("→ %s %s\n", e.Tool.Name, describe(e.Tool.Input))
	case protocol.EventToolResult:
		mark := "✓"
		if e.Tool.IsError {
			mark = "✗"
		}
		p.printf("  %s %s (%dms)\n", mark, oneLine(firstLine(e.Tool.Output)), e.Tool.DurationMS)
	case protocol.EventCheck:
		c := e.Check
		mark := "✓"
		switch {
		case c.Passed:
		case c.PreExisting || c.Stage == protocol.CheckBaseline:
			mark = "!"
		default:
			mark = "✗"
		}
		label := string(c.Stage)
		if c.Stage == protocol.CheckFinal && c.Round > 1 {
			label = fmt.Sprintf("final, after fix %d", c.Round-1)
		}
		status := fmt.Sprintf("exit %d", c.ExitCode)
		if c.TimedOut {
			status = "timed out"
		}
		p.printf("%s check (%s) %s: %s, %dms\n", mark, label, c.Command, status, c.DurationMS)
	case protocol.EventFinding:
		f := e.Finding
		p.printf("! %s (%s, %s confidence) %s:%d: %s\n", f.Severity, f.Category, f.Confidence, f.Path, f.StartLine, f.Title)
	case protocol.EventReview:
		p.reviewing = false
		p.review(e.Review)
	case protocol.EventCompacted:
		p.printf("(context compacted: %s)\n", e.Text)
	case protocol.EventWarning:
		p.printf("warning: %s\n", e.Text)
	case protocol.EventResumed:
		p.printf("resumed from checkpoint (%s)\n\n", oneLine(e.Text))
	case protocol.EventPlanProposed:
		p.printf("\n── proposed plan ──\n%s\n───────────────────\n", e.Text)
	case protocol.EventCommitted:
		p.printf("\ncommitted %s on %s: %d file(s)\n", short(e.Commit.SHA), e.Commit.Branch, len(e.Commit.Files))
	case protocol.EventTaskFinished:
		r := e.Result
		status := string(r.Status)
		if r.Verified != nil && !*r.Verified {
			status += " (not verified: zenith's checks did not all pass)"
		}
		cost := ""
		if c := r.Usage.CostString(); c != "" {
			cost = ", " + c
		}
		p.printf("\n%s after %d step(s), %d tokens (%d cached)%s\n", status, r.Steps, r.Usage.Total(), r.Usage.CachedInputTokens, cost)
		if u := r.Usage.Review; u != nil {
			cost := ""
			if c := u.CostString(); c != "" {
				cost = ", " + c
			}
			p.printf("  of which the review: %d tokens%s\n", u.Total(), cost)
		}
		if r.Error != "" {
			p.printf("  %s\n", r.Error)
		}
		if r.Summary != "" {
			p.printf("\n%s\n", r.Summary)
		}
		for i, c := range r.Comments {
			if i == 0 {
				p.printf("\nReview comments:\n")
			}
			p.printf("  %s: %s", c.ID, strings.ReplaceAll(string(c.Outcome), "_", " "))
			if c.Note != "" {
				p.printf(" (%s)", oneLine(c.Note))
			}
			p.printf("\n")
		}
		if e.Phase == protocol.PhaseScan {
			p.printf("\n%d new finding(s)\n", len(r.Findings))
		}
		switch {
		case r.Revision && r.CommitSHA != "":
			p.printf("\nThe new commit is on branch %s.\n", r.Branch)
		case r.Worktree == "" && r.CommitSHA != "" && r.Branch != "":
			where := r.BaseBranch
			if where == "" {
				where = short(r.BaseSHA)
			}
			p.printf("\nThe work is on branch %s; your checkout is back on %s.\n", r.Branch, where)
		}
		if r.Worktree != "" {
			p.printf("\nThe work is in %s (branch %s). Remove it when done:\n  git worktree remove %s\n", r.Worktree, r.Branch, r.Worktree)
		}
		if r.Status == protocol.StatusDone && r.CommitSHA != "" && p.resultPath != "" {
			what := "open a pull request"
			if r.Revision {
				what = "update the pull request"
			}
			p.printf("\nTo "+what+":\n  zenith publish --result %s\n", p.resultPath)
		}
		if r.Status == protocol.StatusAwaitingApproval {
			p.printf("\nCheckpoint saved to %s. Next:\n  zenith resume --checkpoint %s --approve\n  zenith resume --checkpoint %s --feedback \"...\"\n", r.Checkpoint, r.Checkpoint, r.Checkpoint)
		}
	}
}

// review prints what a review said: its open remarks.
func (p *progress) review(r *protocol.Review) {
	open := r.Unresolved()
	switch {
	case r.Status == protocol.ReviewIncomplete:
		p.printf("✗ review not completed: %s\n", r.Error)
	case len(open) == 0:
		p.printf("✓ review: no open remarks\n")
	}
	for _, m := range open {
		place := ""
		if m.Path != "" {
			place = m.Path
			if m.Line > 0 {
				place = fmt.Sprintf("%s:%d", m.Path, m.Line)
			}
			place += ": "
		}
		p.printf("! %s %s (%s) %s%s\n", m.ID, m.Severity, m.Kind, place, m.Title)
	}
	p.printf("─────────────────────────\n")
}

// contextSource says where the context window came from.
func contextSource(s protocol.ContextSource) string {
	switch s {
	case protocol.ContextFlag:
		return "from --context-tokens"
	case protocol.ContextTable:
		return "known for this model"
	default:
		return "default for unknown models; set --context-tokens if it has more"
	}
}

// describe renders tool input compactly: string fields, longest last.
func describe(input json.RawMessage) string {
	var m map[string]any
	if json.Unmarshal(input, &m) != nil {
		return oneLine(string(input))
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		switch k {
		case "content", "new_string", "old_string", "summary":
			s, _ := m[k].(string)
			parts = append(parts, fmt.Sprintf("%s=<%d bytes>", k, len(s)))
		default:
			parts = append(parts, fmt.Sprintf("%s=%v", k, m[k]))
		}
	}
	return oneLine(strings.Join(parts, " "))
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return line
}

func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 120 {
		s = s[:117] + "..."
	}
	return s
}

func short(sha string) string {
	if len(sha) > 8 {
		return sha[:8]
	}
	return sha
}
