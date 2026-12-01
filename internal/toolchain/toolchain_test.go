package toolchain

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func fakePath(t *testing.T, bins ...string) {
	t.Helper()
	have := map[string]bool{}
	for _, b := range bins {
		have[b] = true
	}
	old := lookPath
	lookPath = func(b string) (string, error) {
		if have[b] {
			return "/usr/bin/" + b, nil
		}
		return "", errors.New("not found")
	}
	t.Cleanup(func() { lookPath = old })
}

func TestUncovered(t *testing.T) {
	fakePath(t, "go", "python3")
	files := []string{"api/app/Cmd.php", "go-services/a.go", "tools/x.py", "web/src/App.tsx", "README.md", "config/app.PHP"}
	if got := Uncovered(files); !reflect.DeepEqual(got, []string{"api/app/Cmd.php", "web/src/App.tsx", "config/app.PHP"}) {
		t.Errorf("Uncovered = %q", got)
	}
	if got := Missing(files); !reflect.DeepEqual(got, []string{"Node.js", "PHP"}) {
		t.Errorf("Missing = %q", got)
	}
}

func TestNote(t *testing.T) {
	fakePath(t, "go", "node")
	n := Note()
	if !strings.Contains(n, "found in this environment: Go, Node.js.") || !strings.Contains(n, "Not found: Python, PHP") {
		t.Errorf("Note = %s", n)
	}
}
