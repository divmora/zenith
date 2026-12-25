package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/divmora/zenith/internal/harness"
	"github.com/divmora/zenith/internal/scan"
	"github.com/divmora/zenith/pkg/protocol"
)

const scanUsage = `Usage: zenith scan [--persona NAME] [--task "..."] [flags]

Look for problems in a git repository and report them as a list of findings.
A scan only reads: it runs no commands and makes no branch or commit.

With --persona (see zenith personas), it looks for what that specialist looks
for. --task narrows it, e.g. "Only look at internal/api".

Give --known the findings you already have, and they are not reported again.
It takes the result file of an earlier scan, or a JSON array of findings.

Output: progress for humans on stderr; the result JSON, with "findings", on
stdout (or in --result). Findings are kept when a scan stops at a limit.
Exit codes: 0 done (also with findings), 20 budget exceeded, 30 failed,
1 internal error, 2 invalid usage.

Flags:
`

func cmdScan(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("scan", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		_, _ = fmt.Fprint(stderr, scanUsage)
		fs.PrintDefaults()
	}
	var f runFlags
	var known string
	var maxFindings int
	fs.StringVar(&f.task, "task", "", "what to look for or where, instead of everything the persona looks for")
	fs.StringVar(&f.model, "model", os.Getenv("ZENITH_MODEL"), "provider:model, comma-separated for fallbacks (env ZENITH_MODEL)")
	fs.StringVar(&f.persona, "persona", "", "look for what a built-in persona looks for (see zenith personas)")
	fs.StringVar(&f.personaFile, "persona-file", "", "use a persona from a Markdown file (same format as the built-ins)")
	fs.StringVar(&known, "known", "", "JSON file with findings not to report again: an earlier scan's result, or an array of findings (- for stdin)")
	fs.IntVar(&maxFindings, "max-findings", 20, "stop after this many new findings")
	baseFlags(fs, &f)
	if code, ok := parse(fs, args, stderr); !ok {
		return code
	}
	if maxFindings < 1 {
		return f.fail(stderr, "--max-findings must be at least 1")
	}
	if _, err := f.loadPersona(); err != nil {
		return f.fail(stderr, "%v", err)
	}
	f.scan = &harness.ScanConfig{MaxFindings: maxFindings}
	if known != "" {
		var err error
		if f.scan.Known, err = readKnown(known, stdin); err != nil {
			return f.fail(stderr, "--known: %v", err)
		}
	}
	return execute(f, strings.TrimSpace(f.task), nil, stdout, stderr)
}

func readKnown(path string, stdin io.Reader) ([]protocol.Finding, error) {
	var data []byte
	var err error
	if path == "-" {
		data, err = io.ReadAll(stdin)
	} else {
		data, err = os.ReadFile(path)
	}
	if err != nil {
		return nil, err
	}
	return scan.ParseKnown(data)
}
