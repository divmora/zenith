package scan

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/divmora/zenith/internal/policy"
	"github.com/divmora/zenith/internal/tools"
	"github.com/divmora/zenith/pkg/protocol"
)

const source = `package db

func User(id string) {
	db.Query("SELECT * FROM users WHERE id = " + id)
}

func Order(id string) {
	db.Query("SELECT * FROM orders WHERE id = " + id)
}
`

func workspace(t *testing.T, files map[string]string) *policy.Workspace {
	t.Helper()
	dir := t.TempDir()
	for name, text := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ws, err := policy.NewWorkspace(dir)
	if err != nil {
		t.Fatal(err)
	}
	return ws
}

func report(path string, start, end int) tools.FindingInput {
	return tools.FindingInput{Title: "SQL injection in user lookup", Category: "security", Severity: "high", Confidence: "high",
		Path: path, StartLine: start, EndLine: end, Description: "d", SuggestedFix: "f", HowToCheck: "c"}
}

func add(t *testing.T, b *Book, in tools.FindingInput) protocol.Finding {
	t.Helper()
	f, err := b.Add(in)
	if err != nil {
		t.Fatal(err)
	}
	return *f
}

func TestAdd(t *testing.T) {
	b := New(workspace(t, map[string]string{"db/db.go": source}), nil, 5)
	in := report("./db/db.go", 3, 6) // line 6 is blank
	in.Severity = "High "
	f := add(t, b, in)
	if f.Path != "db/db.go" || f.StartLine != 3 || f.EndLine != 5 || f.Severity != protocol.SeverityHigh || f.Fingerprint == "" {
		t.Errorf("finding = %+v", f)
	}
	if want := strings.Join(strings.Split(source, "\n")[2:5], "\n"); f.Evidence != want {
		t.Errorf("evidence:\n%s\nwant:\n%s", f.Evidence, want)
	}

	bad := map[string]func(*tools.FindingInput){
		"severity":       func(in *tools.FindingInput) { in.Severity = "urgent" },
		"category":       func(in *tools.FindingInput) { in.Category = "" },
		"no fix":         func(in *tools.FindingInput) { in.SuggestedFix = " " },
		"long title":     func(in *tools.FindingInput) { in.Title = strings.Repeat("x", 121) },
		"past the end":   func(in *tools.FindingInput) { in.EndLine = 99 },
		"backwards":      func(in *tools.FindingInput) { in.StartLine, in.EndLine = 8, 7 },
		"missing file":   func(in *tools.FindingInput) { in.Path = "nope.go" },
		"outside":        func(in *tools.FindingInput) { in.Path = "../../etc/passwd" },
		"only a bracket": func(in *tools.FindingInput) { in.StartLine, in.EndLine = 9, 9 },
	}
	for name, change := range bad {
		in := report("db/db.go", 8, 8)
		change(&in)
		if _, err := b.Add(in); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
	if len(b.Findings()) != 1 {
		t.Errorf("%d findings", len(b.Findings()))
	}
}

func TestLimit(t *testing.T) {
	b := New(workspace(t, map[string]string{"db.go": source}), nil, 1)
	add(t, b, report("db.go", 4, 4))
	if _, err := b.Add(report("db.go", 8, 8)); !errors.Is(err, ErrLimit) || !b.Full() {
		t.Errorf("err = %v", err)
	}
}

// TestFingerprintSurvivesMoves covers what may change around a finding, or
// in its white space, without making it another finding.
func TestFingerprintSurvivesMoves(t *testing.T) {
	first := add(t, New(workspace(t, map[string]string{"db.go": source}), nil, 5), report("db.go", 4, 4))
	line := strings.Split(source, "\n")[3]
	same := map[string]string{
		"lines above":  strings.Replace(source, "package db\n", "package db\n\nimport \"fmt\"\n\n// more\n", 1),
		"indentation":  strings.Replace(source, line, "\t\t  "+strings.TrimSpace(line)+"  ", 1),
		"CRLF":         strings.ReplaceAll(source, "\n", "\r\n"),
		"other change": strings.Replace(source, "orders", "invoices", 1),
	}
	for name, text := range same {
		at := 0
		for i, l := range strings.Split(text, "\n") {
			if strings.Contains(l, "FROM users") {
				at = i + 1
			}
		}
		f := add(t, New(workspace(t, map[string]string{"db.go": text}), nil, 5), report("db.go", at, at))
		if f.Fingerprint != first.Fingerprint {
			t.Errorf("%s: fingerprint changed", name)
		}
		// And as a known finding, it is found where it is now.
		b := New(workspace(t, map[string]string{"db.go": text}), []protocol.Finding{first}, 5)
		if b.entries[0].start != at {
			t.Errorf("%s: known finding located at %d, want %d", name, b.entries[0].start, at)
		}
	}
	other := add(t, New(workspace(t, map[string]string{"db.go": source}), nil, 5), report("db.go", 8, 8))
	if other.Fingerprint == first.Fingerprint {
		t.Error("different code has the same fingerprint")
	}
}

func TestKnownFindingsAreNotReportedAgain(t *testing.T) {
	ws := workspace(t, map[string]string{"db.go": source})
	known := []protocol.Finding{add(t, New(ws, nil, 5), report("db.go", 4, 4))}
	b := New(ws, known, 5)
	if list, more := b.KnownList(); more != 0 || list != "- K1 [security] db.go:4: SQL injection in user lookup" {
		t.Errorf("known list = %q, %d more", list, more)
	}

	exact := report("db.go", 4, 4)
	reworded := report("db.go", 3, 5) // another range, title and category
	reworded.Title, reworded.Category = "Unescaped id", "bug"
	for name, in := range map[string]tools.FindingInput{"exact": exact, "reworded": reworded} {
		if _, err := b.Add(in); err == nil || !strings.Contains(err.Error(), "K1") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	// A different problem on the same line can still be reported, with
	// its own fingerprint, and is known from then on.
	exact.Title, exact.DifferentFrom = "Query without a timeout", "k1"
	f := add(t, b, exact)
	if f.Fingerprint == known[0].Fingerprint {
		t.Error("two findings share a fingerprint")
	}
	if _, err := b.Add(exact); err == nil || !strings.Contains(err.Error(), "F1") {
		t.Errorf("second report: err = %v", err)
	}
	b = New(ws, append(known, f), 5)
	if b.entries[0].start != 4 || b.entries[1].start != 4 {
		t.Errorf("entries = %+v", b.entries)
	}
	add(t, b, report("db.go", 8, 8))
}

func TestIdenticalCodeTwice(t *testing.T) {
	text := "a()\nresp, _ := http.Get(u)\nb()\nresp, _ := http.Get(u)\n"
	ws := workspace(t, map[string]string{"x.go": text})
	b := New(ws, nil, 5)
	one, two := add(t, b, report("x.go", 2, 2)), add(t, b, report("x.go", 4, 4))
	if one.Fingerprint == two.Fingerprint {
		t.Error("two places share a fingerprint")
	}
	b = New(ws, []protocol.Finding{two}, 5)
	if b.entries[0].start != 4 {
		t.Errorf("located at %d", b.entries[0].start)
	}
	if f := add(t, b, report("x.go", 2, 2)); f.Fingerprint != one.Fingerprint {
		t.Error("the fingerprint depends on the known findings")
	}
}

func TestKnownFindingWhoseCodeIsGone(t *testing.T) {
	known := []protocol.Finding{
		{Fingerprint: "v1-00000000000000000000000000000000-1-0", Title: "Old\nproblem", Path: "db.go", StartLine: 4, EndLine: 4},
		{Fingerprint: "from-elsewhere", Title: "Other", Path: "../../etc/passwd", StartLine: 1, EndLine: 1},
	}
	b := New(workspace(t, map[string]string{"db.go": source}), known, 5)
	if list, _ := b.KnownList(); !strings.HasPrefix(list, "- K1 [] db.go: Old problem\n- K2 ") {
		t.Errorf("list = %q", list)
	}
	add(t, b, report("db.go", 4, 4)) // its old line numbers mean nothing now
}

func TestSecretsInFindings(t *testing.T) {
	ws := workspace(t, map[string]string{
		"a.go":    "package a\n\nconst password = \"hunter2\"\n\nfunc f() { login(\"root\", \"swordfish\") }\n",
		"key.pem": "-----BEGIN PRIVATE KEY-----\nMIIEvQIBADANBgkqhkiG9w0BAQEFAASC\n-----END PRIVATE KEY-----\n",
	})
	b := New(ws, nil, 5)
	in := report("a.go", 3, 3)
	in.Description = "The password hunter2 is in the code."
	in.SuggestedFix = "Replace hunter2."
	flagged := report("a.go", 5, 5)
	flagged.ContainsSecret = true
	flagged.Title = "Password swordfish in the code"
	for _, in := range []tools.FindingInput{in, flagged, report("key.pem", 2, 2)} {
		data, _ := json.Marshal(add(t, b, in))
		for _, s := range []string{"hunter2", "swordfish", "MIIEvQ"} {
			if strings.Contains(string(data), s) {
				t.Errorf("%s is in the finding: %s", s, data)
			}
		}
		if !strings.Contains(string(data), "[REDACTED]") {
			t.Errorf("nothing was redacted: %s", data)
		}
	}
	// Flagged or not, a known finding is recognised.
	flagged.ContainsSecret = false
	if _, err := New(ws, b.Findings(), 5).Add(flagged); err == nil {
		t.Error("the known finding was reported again")
	}
}

func TestParseKnown(t *testing.T) {
	f := protocol.Finding{Fingerprint: "x", Path: "a.go", Title: "T"}
	list, _ := json.Marshal([]protocol.Finding{f})
	result, _ := json.Marshal(protocol.Result{V: 1, Findings: []protocol.Finding{f}})
	for _, data := range [][]byte{list, result} {
		if got, err := ParseKnown(data); err != nil || len(got) != 1 || got[0] != f {
			t.Errorf("ParseKnown(%s) = %+v, %v", data, got, err)
		}
	}
	if got, err := ParseKnown([]byte(`{"v":1,"status":"done"}`)); err != nil || len(got) != 0 {
		t.Errorf("result without findings: %v %v", got, err)
	}
	for _, bad := range []string{"", "nope", `[{"title":"x","path":"y"}]`} {
		if _, err := ParseKnown([]byte(bad)); err == nil {
			t.Errorf("ParseKnown(%q): want an error", bad)
		}
	}
}
