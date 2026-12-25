// Package secrets finds credentials in text: in the changes zenith is about
// to commit, and in what it writes to events, results and pull requests.
//
// The rules are high-precision patterns (from code-review-bot) plus one
// rule for values assigned to obviously secret names. A Redactor also
// remembers every value it has seen, so a token first read from a file is
// hidden later in the command that moves it.
package secrets

import (
	"regexp"
	"sort"
	"strings"
	"sync"
)

// Redacted replaces a secret value.
const Redacted = "[REDACTED]"

type rule struct {
	name string
	re   *regexp.Regexp
}

var rules = []rule{
	{"AWS access key ID", regexp.MustCompile(`\b(?:AKIA|ASIA|ABIA|ACCA)[0-9A-Z]{16}\b`)},
	{"GitHub token", regexp.MustCompile(`\b(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{36,}\b|\bgithub_pat_[A-Za-z0-9_]{60,}\b`)},
	{"GitLab token", regexp.MustCompile(`\bglpat-[A-Za-z0-9_\-]{20,}\b`)},
	{"Slack token", regexp.MustCompile(`\bxox[abposr]-[A-Za-z0-9-]{10,}\b`)},
	{"Stripe live key", regexp.MustCompile(`\b[rs]k_live_[A-Za-z0-9]{20,}\b`)},
	{"Google API key", regexp.MustCompile(`\bAIza[0-9A-Za-z_\-]{35}\b`)},
	{"OpenAI API key", regexp.MustCompile(`\bsk-(?:proj-|svcacct-)?[A-Za-z0-9_\-]{32,}\b`)},
	{"Anthropic API key", regexp.MustCompile(`\bsk-ant-[A-Za-z0-9_\-]{32,}\b`)},
	{"private key", regexp.MustCompile(`-----BEGIN (?:RSA |EC |DSA |OPENSSH |PGP |ENCRYPTED )?PRIVATE KEY( BLOCK)?-----`)},
	{"JWT", regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\b`)},
}

// assigned matches a quoted or bare value assigned to a secret-looking
// name: api_key = "...", 'token' => '...', AWS_SECRET_ACCESS_KEY=..., and
// so on. Group 1 is the value.
var assigned = regexp.MustCompile(`(?i)(?:api[_-]?key|api[_-]?token|access[_-]?token|auth[_-]?token|secret(?:[_-]?access)?[_-]?key|client[_-]?secret|secret|password|passwd|private[_-]?key|token)["']?\s*(?:=>|:=|=|:)\s*["']?([A-Za-z0-9+/_\-.~=]{16,})`)

// placeholder values look like references, not secrets.
func placeholder(v string) bool {
	l := strings.ToLower(v)
	if strings.Trim(l, "x*.-_") == "" {
		return true
	}
	for _, p := range []string{"example", "changeme", "placeholder", "your", "dummy", "redacted", "test", "sample", "xxxx"} {
		if strings.Contains(l, p) {
			return true
		}
	}
	return false
}

// Find returns the rule names that match text (each name once).
func Find(text string) []string {
	var out []string
	for _, r := range rules {
		if r.re.MatchString(text) {
			out = append(out, r.name)
		}
	}
	for _, m := range assigned.FindAllStringSubmatch(text, -1) {
		if !placeholder(m[1]) {
			out = append(out, "secret assignment")
			break
		}
	}
	return out
}

// values returns the secret values in text.
func values(text string) []string {
	var out []string
	for _, r := range rules {
		out = append(out, r.re.FindAllString(text, -1)...)
	}
	for _, m := range assigned.FindAllStringSubmatch(text, -1) {
		if !placeholder(m[1]) {
			out = append(out, m[1])
		}
	}
	return append(out, keyBody(text)...)
}

var (
	keyHeader = regexp.MustCompile(`-----BEGIN (?:[A-Z]+ )*PRIVATE KEY(?: BLOCK)?-----`)
	// lineBreak also splits keys written on one line with escaped breaks.
	lineBreak = regexp.MustCompile(`\r?\n|(?:\\r)?\\n`)
	// lineNumber is what read_file puts before a line.
	lineNumber = regexp.MustCompile(`^\s*\d+\t`)
	keyLine    = regexp.MustCompile(`^[A-Za-z0-9+/=]+$`)
	keyAttr    = regexp.MustCompile(`^(?:Proc-Type|DEK-Info|Version|Comment):`)
)

// minKeyLine keeps the short last line of a key from being learned as a
// value of its own, which would hide ordinary words elsewhere.
const minKeyLine = 16

// keyBody returns the lines between the header and footer of every private
// key in text: the header alone is not the secret.
func keyBody(text string) []string {
	var out []string
	for _, at := range keyHeader.FindAllStringIndex(text, -1) {
		// The first piece is the rest of the header's own line.
	lines:
		for _, l := range lineBreak.Split(text[at[1]:], -1) {
			l = strings.Trim(lineNumber.ReplaceAllString(l, ""), " \t\r\"'`,+\\")
			switch {
			case l == "" || keyAttr.MatchString(l):
				continue
			case keyLine.MatchString(l):
				if len(l) >= minKeyLine {
					out = append(out, l)
				}
				continue
			default:
				break lines // the footer, or something that isn't a key
			}
		}
	}
	return out
}

// Redactor hides secrets in text and remembers the values it has seen.
// The zero value is not usable; use NewRedactor. A nil *Redactor does
// nothing.
type Redactor struct {
	mu     sync.Mutex
	known  map[string]bool
	sorted []string // known, longest first
}

// NewRedactor returns an empty Redactor.
func NewRedactor() *Redactor { return &Redactor{known: map[string]bool{}} }

// Learn records the secret values in text without changing it, so they
// are redacted wherever they appear later.
func (r *Redactor) Learn(text string) {
	if r == nil || text == "" {
		return
	}
	vs := values(text)
	if len(vs) == 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	added := false
	for _, v := range vs {
		if !r.known[v] {
			r.known[v] = true
			added = true
		}
	}
	if added {
		r.sorted = r.sorted[:0]
		for v := range r.known {
			r.sorted = append(r.sorted, v)
		}
		sort.Slice(r.sorted, func(i, j int) bool { return len(r.sorted[i]) > len(r.sorted[j]) })
	}
}

// Redact learns from text and returns it with every known secret value
// replaced by [REDACTED].
func (r *Redactor) Redact(text string) string {
	if r == nil || text == "" {
		return text
	}
	r.Learn(text)
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, v := range r.sorted {
		if strings.Contains(text, v) {
			text = strings.ReplaceAll(text, v, Redacted)
		}
	}
	return text
}

// Finding is a possible secret in a change.
type Finding struct {
	Path string `json:"path"`
	Line int    `json:"line"`
	Rule string `json:"rule"`
}

// ScanDiff reads a unified diff (git diff -U0 is enough) and reports the
// added lines that look like credentials. Lines with "zenith:allow" are
// skipped.
func ScanDiff(diff string) []Finding {
	var out []Finding
	path, line := "", 0
	for _, l := range strings.Split(diff, "\n") {
		switch {
		case strings.HasPrefix(l, "+++ "):
			path = strings.TrimPrefix(strings.TrimPrefix(l, "+++ "), "b/")
		case strings.HasPrefix(l, "@@"):
			line = hunkStart(l)
		case strings.HasPrefix(l, "+"):
			if !strings.Contains(l, "zenith:allow") {
				for _, name := range Find(l[1:]) {
					out = append(out, Finding{Path: path, Line: line, Rule: name})
				}
			}
			line++
		case strings.HasPrefix(l, " "):
			line++
		}
	}
	return out
}

// hunkStart reads the new-file start line from "@@ -a,b +c,d @@".
func hunkStart(h string) int {
	i := strings.Index(h, "+")
	if i < 0 {
		return 0
	}
	n := 0
	for _, c := range h[i+1:] {
		if c < '0' || c > '9' {
			break
		}
		n = n*10 + int(c-'0')
	}
	return n
}
