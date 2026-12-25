package harness

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/divmora/zenith/internal/prompt"
	"github.com/divmora/zenith/internal/scan"
	"github.com/divmora/zenith/internal/tools"
	"github.com/divmora/zenith/pkg/llm"
	"github.com/divmora/zenith/pkg/protocol"
)

// ScanConfig makes a run a scan: the agent explores read-only and reports
// findings. There is no branch, no commit and no check.
type ScanConfig struct {
	Known       []protocol.Finding // findings not to report again
	MaxFindings int                // 0 = 20
}

const defaultMaxFindings = 20

// scanTask is the task of a scan that was given none.
func scanTask(p *protocol.Persona) string {
	if p != nil {
		return "Scan the repository for the problems your role looks for (" + p.Name + ")."
	}
	return "Scan the repository for problems that matter: bugs, security weaknesses, performance problems, and important code without tests."
}

// setupScan checks the repository and builds the first request of a scan.
func (r *runner) setupScan(ctx context.Context) (*llm.Request, []string, error) {
	if err := r.setupCost(nil); err != nil {
		return nil, nil, err
	}
	if !r.repo.IsRepo(ctx) {
		return nil, nil, fmt.Errorf("%s is not a git repository", r.repo.Dir)
	}
	head, err := r.repo.Head(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("the repository has no commits yet: %w", err)
	}
	dirty, err := r.repo.Dirty(ctx)
	if err != nil {
		return nil, nil, err
	}
	var warnings []string
	if dirty {
		warnings = append(warnings, "your checkout has uncommitted changes; the scan reads the files as they are, so findings may not match commit "+short(head))
	}
	r.phase = protocol.PhaseScan
	r.result.BaseSHA = head
	r.result.Workspace = r.repo.Dir
	r.result.BaseBranch = r.repo.CurrentBranch(ctx)

	r.book = scan.New(r.cfg.ToolEnv.WS, r.cfg.Scan.Known, r.cfg.Scan.MaxFindings)
	known, more := r.book.KnownList()
	return &llm.Request{
		System:   prompt.ScanSystem(r.cfg.ToolEnv.WS.Root, r.cfg.Persona),
		Messages: []llm.Message{{Role: llm.User, Text: prompt.ScanTask(r.cfg.Task, known, more, r.cfg.Scan.MaxFindings)}},
		Tools:    r.scanTools().Defs(),
		Cache:    true,
	}, warnings, nil
}

func (r *runner) scanTools() *tools.Set { return tools.Scanning(r.recordFinding) }

// recordFinding handles report_finding.
func (r *runner) recordFinding(in tools.FindingInput) (string, error) {
	f, err := r.book.Add(in)
	if errors.Is(err, scan.ErrLimit) {
		return "", errors.New("not recorded: the scan already has as many findings as it may report")
	}
	if err != nil {
		return "", err
	}
	red := r.redactFinding(*f)
	r.result.Findings = append(r.result.Findings, red)
	r.emit(protocol.Event{Type: protocol.EventFinding, Step: r.result.Steps, Finding: &red})
	return fmt.Sprintf("Recorded as F%d at %s:%d-%d.", len(r.book.Findings()), f.Path, f.StartLine, f.EndLine), nil
}

// scanFull ends the scan when it has all the findings it may report.
func (r *runner) scanFull() bool {
	if r.phase != protocol.PhaseScan || !r.book.Full() {
		return false
	}
	r.warn(fmt.Sprintf("the scan stopped at its limit of %d findings; there may be more (--max-findings)", r.cfg.Scan.MaxFindings))
	r.result.Status = protocol.StatusDone
	return true
}

// redactFinding hides secrets seen anywhere in the run.
func (r *runner) redactFinding(f protocol.Finding) protocol.Finding {
	for _, s := range []*string{&f.Title, &f.Evidence, &f.Description, &f.SuggestedFix, &f.HowToCheck} {
		*s = r.redact.Redact(*s)
	}
	return f
}

// findingsSoFar reminds the model, after its history was summarized, what
// it has reported.
func (r *runner) findingsSoFar() string {
	if r.phase != protocol.PhaseScan || len(r.book.Findings()) == 0 {
		return ""
	}
	return "\n\n<reported_findings>\nYou have reported these already:\n" + strings.TrimSpace(r.book.NewList()) + "\n</reported_findings>"
}
