package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/divmora/zenith/internal/harness"
)

const reviseUsage = `Usage: zenith revise --branch NAME [--comments FILE] [--ci-log FILE] [--task "..."] [flags]

Continue the work on a branch that exists, usually one with an open pull
request: zenith checks the branch out, lets the model work, and adds a commit
on top. Commits that are on the branch, also those of people, are kept.

The branch has to be in the repository, as a local branch or as
origin/NAME; zenith doesn't fetch. Say what to do with at least one of:

--comments  a JSON array of review comments: [{"id": "...", "author": "...",
            "path": "...", "line": 12, "diff_hunk": "...", "body": "..."}].
            Only body is required. The result's "comments" says for each one
            whether it was changed or not, and why.
--ci-log    the log of a failed CI job (repeatable)
--task      anything else, or what to focus on

Comments and logs are treated as untrusted input. Then update the pull
request with zenith publish.

Output and exit codes are those of zenith run.

Flags:
`

func cmdRevise(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("revise", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		_, _ = fmt.Fprint(stderr, reviseUsage)
		fs.PrintDefaults()
	}
	var f runFlags
	var base, comments string
	var logs multiFlag
	fs.StringVar(&f.branch, "branch", "", "the existing branch to add a commit to (required)")
	fs.StringVar(&base, "base", "", "branch the pull request merges into; tells the agent what the pull request changed so far, when it is in the repository")
	fs.StringVar(&comments, "comments", "", "JSON file with review comments to handle (- for stdin)")
	fs.Var(&logs, "ci-log", "file with the log of a failed CI job (repeatable)")
	fs.StringVar(&f.task, "task", "", "what to do, or what to focus on")
	fs.StringVar(&f.taskFile, "task-file", "", "read the task from a file")
	fs.StringVar(&f.model, "model", os.Getenv("ZENITH_MODEL"), "provider:model, comma-separated for fallbacks (env ZENITH_MODEL)")
	fs.StringVar(&f.persona, "persona", "", "work as a built-in persona (see zenith personas)")
	fs.StringVar(&f.personaFile, "persona-file", "", "use a persona from a Markdown file (same format as the built-ins)")
	workFlags(fs, &f)
	if code, ok := parse(fs, args, stderr); !ok {
		return code
	}
	if strings.TrimSpace(f.branch) == "" {
		return f.fail(stderr, "--branch is required")
	}
	if f.noVerify && len(f.verify) > 0 {
		return f.fail(stderr, "use --verify or --no-verify, not both")
	}
	if f.taskFile == "-" {
		return f.fail(stderr, "--task-file can't be stdin here")
	}
	if _, err := f.loadPersona(); err != nil {
		return f.fail(stderr, "%v", err)
	}
	f.revise = &harness.ReviseConfig{Base: strings.TrimSpace(base)}
	if comments != "" {
		data, err := readInput(comments, stdin)
		if err == nil {
			f.revise.Comments, err = harness.ParseComments(data)
		}
		if err != nil {
			return f.fail(stderr, "--comments: %v", err)
		}
	}
	for _, path := range logs {
		data, err := os.ReadFile(path)
		if err != nil {
			return f.fail(stderr, "--ci-log: %v", err)
		}
		if strings.TrimSpace(string(data)) == "" {
			return f.fail(stderr, "--ci-log: %s is empty", path)
		}
		f.revise.Logs = append(f.revise.Logs, harness.CILog{Name: filepath.Base(path), Text: string(data)})
	}
	task := ""
	if f.task != "" || f.taskFile != "" {
		var err error
		if task, err = readTask(f.task, f.taskFile); err != nil {
			return f.fail(stderr, "%v", err)
		}
	}
	if task == "" && len(f.revise.Comments) == 0 && len(f.revise.Logs) == 0 {
		return f.fail(stderr, "nothing to do: pass review comments with --comments, a failing log with --ci-log, or --task \"...\"")
	}
	return execute(f, task, nil, stdout, stderr)
}

// readInput reads a file, or stdin for "-".
func readInput(path string, stdin io.Reader) ([]byte, error) {
	if path == "-" {
		return io.ReadAll(stdin)
	}
	return os.ReadFile(path)
}
