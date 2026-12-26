package gitx

import (
	"bufio"
	"context"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/divmora/zenith/internal/policy"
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

// TestPushProxy checks that a push goes through the proxy, login included,
// and that the login stays out of the error.
func TestPushProxy(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	g := Git{Dir: dir}
	for _, args := range [][]string{{"init", "--quiet"}, {"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "--quiet", "--allow-empty", "-m", "x"}} {
		if _, err := g.Run(ctx, args...); err != nil {
			t.Fatal(err)
		}
	}
	sha, err := g.Head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range policy.ProxyVars {
		t.Setenv(n, "")
		_ = os.Unsetenv(n)
	}

	// A proxy that asks for a login (some git versions send it only then),
	// records what it gets and refuses it.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	seen := make(chan *http.Request, 10)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			answer := "403 Forbidden"
			if r, err := http.ReadRequest(bufio.NewReader(c)); err == nil {
				if r.Header.Get("Proxy-Authorization") == "" {
					answer = "407 Proxy Authentication Required\r\nProxy-Authenticate: Basic realm=\"proxy\""
				} else {
					seen <- r
				}
			}
			_, _ = c.Write([]byte("HTTP/1.1 " + answer + "\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"))
			_ = c.Close()
		}
	}()
	push := func() error {
		_, err := g.Push(ctx, "https://git.invalid/acme/demo.git", sha, "b", PushOptions{})
		return err
	}
	t.Setenv("HTTPS_PROXY", "http://user:proxy-password@"+ln.Addr().String())
	if err := push(); err == nil {
		t.Fatal("the push should fail: the proxy refuses it")
	}
	select {
	case r := <-seen:
		if _, pw, _ := (&http.Request{Header: http.Header{"Authorization": r.Header["Proxy-Authorization"]}}).BasicAuth(); r.Method != http.MethodConnect || r.Host != "git.invalid:443" || pw != "proxy-password" {
			t.Errorf("proxy got %s %s, password %q", r.Method, r.Host, pw)
		}
	default:
		t.Error("the push did not reach the proxy with its login")
	}

	t.Setenv("HTTPS_PROXY", "http://user:proxy-password@/")
	if err := push(); err == nil || strings.Contains(err.Error(), "proxy-password") {
		t.Errorf("push with a bad proxy URL = %v", err)
	}
}

func TestDiffWorktree(t *testing.T) {
	dir := t.TempDir()
	g := Git{Dir: dir}
	ctx := context.Background()
	put := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	must := func(args ...string) string {
		t.Helper()
		out, err := g.Run(ctx, args...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	must("init", "-q", "-b", "main")
	put("old.txt", "old\n")
	must("add", ".")
	must("-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "init")
	base := must("rev-parse", "HEAD")
	put("old.txt", "changed\n")
	put("né w.txt", "new\n")
	put("skip.log", "noise\n")
	before := must("status", "--porcelain")

	diff, files, err := g.DiffWorktree(ctx, base, ":(exclude,glob)**/*.log")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 || files[1] != "old.txt" && files[0] != "old.txt" {
		t.Errorf("files = %q", files)
	}
	if !strings.Contains(diff, "+changed") || !strings.Contains(diff, "+new") || strings.Contains(diff, "noise") {
		t.Errorf("diff:\n%s", diff)
	}
	if after := must("status", "--porcelain"); after != before {
		t.Errorf("the index changed:\n%s\nwas:\n%s", after, before)
	}
}

// An edit of the same size, in the same second as the checkout, must show.
func TestDiffWorktreeSeesQuickEdits(t *testing.T) {
	dir := t.TempDir()
	g := Git{Dir: dir}
	ctx := context.Background()
	file := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(file, []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"add", "."},
		{"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "init"},
	} {
		if _, err := g.Run(ctx, args...); err != nil {
			t.Fatal(err)
		}
	}
	// Pin the times: the file and the index are as old as each other, and
	// the edit doesn't change them.
	at := time.Now().Add(-time.Hour).Truncate(time.Second)
	index := filepath.Join(dir, ".git", "index")
	if err := os.Chtimes(file, at, at); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Run(ctx, "update-index", "--refresh"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{file, index} {
		if err := os.Chtimes(p, at, at); err != nil {
			t.Fatal(err)
		}
	}
	if _, files, err := g.DiffWorktree(ctx, "HEAD"); err != nil || len(files) != 1 {
		t.Errorf("files = %q, %v", files, err)
	}
}
