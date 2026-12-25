package secrets

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Evidence of a finding is code around a possible secret, so it is masked
// more strictly than other output: short and low-entropy values count too.
// The result depends only on the text, never on what was seen before, so
// the same code always gives the same evidence.

const secretName = `(?:passw(?:or)?d|passphrase|pwd|secret|token|api[_-]?key|access[_-]?key|private[_-]?key|credential)[a-z0-9_\-]*`

var (
	// literalAssigned matches a quoted value given to a secret-looking
	// name, with an optional type: password = "x", 'token' => 'x',
	// const apiKey: string = "x".
	literalAssigned = regexp.MustCompile("(?i)" + secretName + `["'\]]*(?:\s*:\s*\w+|\s+\w+)?\s*(?:=>|:=|===?|!==?|=|:)\s*(?:"([^"]+)"|'([^']+)'|` + "`([^`]+)`)")
	// bareAssigned is the same without quotes, for configuration files.
	bareAssigned = regexp.MustCompile(`(?i)^\s*(?:-\s+)?(?:export\s+)?[\w.\-]*` + secretName + `\s*[:=]\s*([^\s"'#][^\s#]*)`)
	urlPassword  = regexp.MustCompile(`://[^\s:/@"']*:([^\s@/"']+)@`)
	quoted       = regexp.MustCompile(`"([^"]+)"|'([^']+)'|` + "`([^`]+)`")
	afterAssign  = regexp.MustCompile(`(?:=>|:=|=|:)\s*(\S.*)$`)
	// opaque is a bare word that could be a value on its own.
	opaque = regexp.MustCompile(`[^\s,;(){}\[\]]*\d[^\s,;(){}\[\]]*`)
)

// envRef is a value that only names where the secret comes from.
var envRef = regexp.MustCompile(`^(?:\$\{.*|\{\{.*|\$[A-Z_][A-Z0-9_]*)$`)

// MaskLines splits a file into lines and masks the secrets in them. The
// lines keep their numbers.
func MaskLines(path, text string) []string {
	lines := strings.Split(NewRedactor().Redact(text), "\n")
	config := isConfig(path)
	for i, l := range lines {
		lines[i] = mask(l, named(l, config))
	}
	return lines
}

// MaskAll hides every value on a line that is said to hold a secret:
// quoted strings, else what is assigned, else long words with a digit.
func MaskAll(line string) string { return mask(line, all(line)) }

// LineValues returns the values MaskLines hides on one line, plus, with
// everything set, the ones MaskAll hides.
func LineValues(path, line string, everything bool) []string {
	out := values(line)
	spans := named(line, isConfig(path))
	if everything {
		spans = append(spans, all(line)...)
	}
	for _, s := range spans {
		out = append(out, line[s[0]:s[1]])
	}
	return out
}

// named finds the values given to secret-looking names.
func named(line string, config bool) [][2]int {
	out := append(groups(literalAssigned, line), groups(urlPassword, line)...)
	if config {
		out = append(out, groups(bareAssigned, line)...)
	}
	return out
}

func all(line string) [][2]int {
	if s := groups(quoted, line); len(s) > 0 {
		return s
	}
	if s := groups(afterAssign, line); len(s) > 0 {
		return s
	}
	var out [][2]int
	for _, m := range opaque.FindAllStringIndex(line, -1) {
		if m[1]-m[0] >= 8 {
			out = append(out, [2]int{m[0], m[1]})
		}
	}
	return out
}

// groups returns where every non-empty submatch is, except references and
// values that are hidden already.
func groups(re *regexp.Regexp, s string) [][2]int {
	var out [][2]int
	for _, m := range re.FindAllStringSubmatchIndex(s, -1) {
		for g := 2; g < len(m); g += 2 {
			if m[g] < 0 || m[g] == m[g+1] {
				continue
			}
			if v := s[m[g]:m[g+1]]; !envRef.MatchString(v) && !strings.Contains(v, Redacted) {
				out = append(out, [2]int{m[g], m[g+1]})
			}
		}
	}
	return out
}

func mask(line string, spans [][2]int) string {
	slices.SortFunc(spans, func(a, b [2]int) int { return a[0] - b[0] })
	var b strings.Builder
	at := 0
	for _, s := range spans {
		if s[0] >= at {
			b.WriteString(line[at:s[0]] + Redacted)
		}
		at = max(at, s[1])
	}
	return b.String() + line[at:]
}

func isConfig(path string) bool {
	base := strings.ToLower(filepath.Base(path))
	if strings.HasPrefix(base, ".env") || strings.HasPrefix(base, "dockerfile") {
		return true
	}
	switch filepath.Ext(base) {
	case ".env", ".yml", ".yaml", ".ini", ".cfg", ".conf", ".properties", ".toml", ".txt", ".tfvars":
		return true
	}
	return false
}
