package gitx

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

func TestChangedFiles(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write := func(path, content string) {
		t.Helper()
		full := filepath.Join(dir, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	g := Git{Dir: dir}

	git("init", "-q")
	write("a/edited.txt", "one\n")
	write("gone.txt", "gone\n")
	write("old name.txt", "a file long enough to be seen as renamed\n")
	git("add", ".")
	git("-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "init")
	if files, err := g.ChangedFiles(ctx); err != nil || len(files) != 0 {
		t.Fatalf("clean tree: %q, %v", files, err)
	}

	write("a/edited.txt", "two\n") // not staged: " M path", first in the output
	git("mv", "old name.txt", "new name.txt")
	if err := os.Remove(filepath.Join(dir, "gone.txt")); err != nil {
		t.Fatal(err)
	}
	write("new/café.txt", "x\n")

	files, err := g.ChangedFiles(ctx)
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(files)
	if want := []string{"a/edited.txt", "gone.txt", "new name.txt", "new/café.txt"}; !slices.Equal(files, want) {
		t.Errorf("files = %q, want %q", files, want)
	}
}
