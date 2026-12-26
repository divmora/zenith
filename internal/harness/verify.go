package harness

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/divmora/zenith/internal/prompt"
	"github.com/divmora/zenith/internal/verify"
	"github.com/divmora/zenith/pkg/llm"
	"github.com/divmora/zenith/pkg/protocol"
)

// runBaseline runs the checks before any change, so failures that were
// already there are not blamed on the agent, and tells the model about
// them in its first message. It returns false when the run's time ran out.
func (r *runner) runBaseline(ctx context.Context, req *llm.Request) bool {
	if len(r.checks) == 0 {
		return true
	}
	checks, err := verify.Run(ctx, r.cfg.ToolEnv, r.checks, r.requiredChecks, protocol.CheckBaseline, 0, r.cfg.CheckTimeout)
	r.baseline = checks
	for i := range checks {
		r.emit(protocol.Event{Type: protocol.EventCheck, Check: &checks[i]})
	}
	if err != nil {
		return ctx.Err() == nil
	}
	var missing []string
	for _, c := range checks {
		if c.Unavailable {
			missing = append(missing, c.Command)
		}
	}
	if len(missing) > 0 {
		r.warn("these checks cannot run here (command not found or not executable), so they cannot verify the change: " + strings.Join(missing, "; "))
	}
	if report := verify.Report(checks); report != "" {
		last := &req.Messages[len(req.Messages)-1]
		note := prompt.BaselineFailing
		if r.cfg.Revise != nil {
			note = prompt.ReviseBaselineFailing
		}
		last.Text += note(report)
	}
	return true
}

// checkFinished runs the checks after the agent says it is done and, when
// they are fine, has the change reviewed. Either can send the work back:
// it then returns the message for the model and again=true.
func (r *runner) checkFinished(ctx, parent context.Context) (report string, again bool) {
	report, again = r.verifyFinished(ctx, parent)
	if again || r.result.Status != protocol.StatusDone || r.cfg.Review == nil {
		return report, again
	}
	return r.reviewFinished(ctx, parent)
}

// checkRound numbers the final checks: one more each time the work was
// sent back, by a failing check or a review.
func (r *runner) checkRound() int {
	n := r.fixRounds + 1
	if r.result.Review != nil {
		n += r.result.Review.SentBack
	}
	return n
}

// verifyFinished runs the checks after the agent says it is done, and sets
// the final status. When failures remain that the agent should fix and fix
// attempts are left, it returns the message for the model and again=true;
// the run goes on.
func (r *runner) verifyFinished(ctx, parent context.Context) (report string, again bool) {
	if len(r.checks) == 0 {
		r.result.Status = protocol.StatusDone
		return "", false
	}
	checks, err := verify.Run(ctx, r.cfg.ToolEnv, r.checks, r.requiredChecks, protocol.CheckFinal, r.checkRound(), r.cfg.CheckTimeout)
	v := verify.Judge(r.baseline, checks)
	r.recordFinal(checks, v)
	if err != nil {
		r.stopCtx(parent)
		return "", false
	}
	if len(v.Unavailable) > 0 && r.requiredChecks {
		// A check the user asked for can't run: the agent can't fix that.
		r.stop(protocol.StatusFailed, "a required check could not run (command not found or not executable): "+strings.Join(v.Unavailable, "; "))
		return "", false
	}
	if !v.Blocking {
		r.result.Status = protocol.StatusDone
		var pre []string
		for _, c := range checks {
			if c.PreExisting {
				pre = append(pre, c.Command)
			}
		}
		if len(pre) > 0 {
			r.warn("checks that already failed before the change still fail, so the change is not verified: " + strings.Join(pre, "; "))
		}
		if len(v.Unavailable) > 0 {
			r.warn("checks that could not run, so the change is not verified: " + strings.Join(v.Unavailable, "; "))
		}
		return "", false
	}
	// Work a review sent back gets its own fix attempts.
	attempts := r.fixRounds - r.fixBase
	if attempts < r.cfg.MaxFixAttempts {
		r.fixRounds++
		r.round = fmt.Sprintf("fix round %d", r.fixRounds)
		r.roundStart = r.result.Steps
		return prompt.VerifyFailed(verify.Report(checks), attempts+1, r.cfg.MaxFixAttempts), true
	}
	var failed []string
	for _, c := range checks {
		if !c.Passed && !c.PreExisting && !c.Unavailable {
			failed = append(failed, c.Command)
		}
	}
	r.stop(protocol.StatusFailed, fmt.Sprintf("verification failed after %d fix attempt(s): %s", attempts, strings.Join(failed, "; ")))
	return "", false
}

// recordFinal emits the final checks and keeps them in the result.
func (r *runner) recordFinal(checks []protocol.Check, v verify.Verdict) {
	for i := range checks {
		r.emit(protocol.Event{Type: protocol.EventCheck, Check: &checks[i]})
	}
	r.result.Checks = append(append([]protocol.Check(nil), r.baseline...), checks...)
	verified := v.Verified
	r.result.Verified = &verified
	r.finalChecked = true
}

// fixRoundOver reports whether the current round (after failing checks or a
// review) has used its share of model calls without the agent calling
// finish again (issue #10).
func (r *runner) fixRoundOver() bool {
	return r.round != "" && r.cfg.MaxFixSteps > 0 && r.result.Steps-r.roundStart >= r.cfg.MaxFixSteps
}

// checkStopped runs the checks on work left by a run that stopped early
// (budget, model failure, the agent gave up), so the result and the commit
// say whether that work is broken (issue #11). The run's status does not
// change.
func (r *runner) checkStopped(parent context.Context) {
	if len(r.checks) == 0 || r.finalChecked || parent.Err() != nil {
		return
	}
	if out, err := r.git.Run(parent, "status", "--porcelain"); err != nil || out == "" {
		head, herr := r.git.Head(parent)
		if herr != nil || head == r.result.BaseSHA {
			return // nothing changed: nothing to check
		}
	}
	timeout := min(r.cfg.CheckTimeout, 5*time.Minute)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), timeout*time.Duration(len(r.checks))+time.Minute)
	defer cancel()
	checks, err := verify.Run(ctx, r.cfg.ToolEnv, r.checks, r.requiredChecks, protocol.CheckFinal, r.checkRound(), timeout)
	if err != nil && len(checks) == 0 {
		r.warn("could not run the checks on the unfinished work: " + err.Error())
		return
	}
	r.recordFinal(checks, verify.Judge(r.baseline, checks))
}
