// Package gitx runs git for zenith itself (not for the model).
//
// The model can run arbitrary commands, so it can change .git/config and
// .gitattributes. Git executes some settings (fsmonitor, hooks, filter
// drivers, external diff, pagers), so every call here turns those off and
// runs with the same scrubbed environment as the model's commands: even if
// something slips through, it gets no secrets. Only Push gets more: the
// host token and the proxy.
package gitx

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/divmora/zenith/internal/policy"
)

// safeConfig disables settings that make git run other programs.
var safeConfig = []string{
	"-c", "core.fsmonitor=false",
	"-c", "core.hooksPath=/dev/null",
	"-c", "core.pager=cat",
	"-c", "core.sshCommand=false",
	"-c", "diff.external=",
	"-c", "protocol.allow=never",
	"-c", "credential.helper=",
	"-c", "commit.gpgSign=false",
	"-c", "tag.gpgSign=false",
	"-c", "safe.directory=*",
}

// Git runs git in one repository.
type Git struct {
	Dir string
}

// Run runs git with args and returns trimmed stdout. The error includes stderr.
func (g Git) Run(ctx context.Context, args ...string) (string, error) {
	out, err := g.RunRaw(ctx, args...)
	return strings.TrimSpace(out), err
}

// RunRaw is Run without trimming (for -z output).
func (g Git) RunRaw(ctx context.Context, args ...string) (string, error) {
	return g.runEnv(ctx, nil, args...)
}

func (g Git) runEnv(ctx context.Context, env []string, args ...string) (string, error) {
	full := append(append([]string{"-C", g.Dir}, safeConfig...), args...)
	cmd := exec.CommandContext(ctx, "git", full...)
	cmd.Env = append(append(policy.CommandEnv(nil), "GIT_CONFIG_NOSYSTEM=1", "GIT_ATTR_NOSYSTEM=1", "GIT_OPTIONAL_LOCKS=0"), env...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}

// IsRepo reports whether Dir is inside a git work tree.
func (g Git) IsRepo(ctx context.Context) bool {
	out, err := g.Run(ctx, "rev-parse", "--is-inside-work-tree")
	return err == nil && out == "true"
}

// Head returns the current commit SHA.
func (g Git) Head(ctx context.Context) (string, error) { return g.Run(ctx, "rev-parse", "HEAD") }

// CurrentBranch returns the branch name, or "" when HEAD is detached.
func (g Git) CurrentBranch(ctx context.Context) string {
	out, err := g.Run(ctx, "symbolic-ref", "--quiet", "--short", "HEAD")
	if err != nil {
		return ""
	}
	return out
}

// Dirty reports whether the work tree has uncommitted or untracked changes.
func (g Git) Dirty(ctx context.Context) (bool, error) {
	out, err := g.Run(ctx, "status", "--porcelain", "--untracked-files=normal")
	if err != nil {
		return false, err
	}
	return out != "", nil
}

// ChangedFiles lists the files with uncommitted changes, untracked ones
// included. A renamed file is listed under its new name.
func (g Git) ChangedFiles(ctx context.Context) ([]string, error) {
	out, err := g.RunRaw(ctx, "status", "--porcelain", "-z", "--untracked-files=all")
	if err != nil {
		return nil, err
	}
	var files []string
	entries := strings.Split(out, "\x00")
	for i := 0; i < len(entries); i++ {
		e := entries[i] // "XY path"
		if len(e) < 4 {
			continue
		}
		files = append(files, e[3:])
		if strings.ContainsAny(e[:2], "RC") {
			i++ // the next entry is the old name
		}
	}
	return files, nil
}

// DiffWorktree returns the diff from base to the files as they are now,
// untracked ones included, and the names of the changed files. pathspecs
// narrow what counts. The repository's index is not touched: a copy is used.
func (g Git) DiffWorktree(ctx context.Context, base string, pathspecs ...string) (diff string, files []string, err error) {
	dir, err := os.MkdirTemp("", "zenith-index-")
	if err != nil {
		return "", nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	index := filepath.Join(dir, "index")
	src, err := g.Run(ctx, "rev-parse", "--git-path", "index")
	if err != nil {
		return "", nil, err
	}
	if !filepath.IsAbs(src) {
		src = filepath.Join(g.Dir, src)
	}
	// The copy keeps git's stat cache, so unchanged files aren't hashed again.
	if data, err := os.ReadFile(src); err == nil {
		if err := os.WriteFile(index, data, 0o600); err != nil {
			return "", nil, err
		}
		// And its time: git compares files with it to find those that were
		// edited right after they were staged, at the same size.
		if fi, err := os.Stat(src); err == nil {
			if err := os.Chtimes(index, fi.ModTime(), fi.ModTime()); err != nil {
				return "", nil, err
			}
		}
	} else if !os.IsNotExist(err) {
		return "", nil, err
	}
	env := []string{"GIT_INDEX_FILE=" + index}
	if _, err := g.runEnv(ctx, env, append([]string{"add", "--all", "--", "."}, pathspecs...)...); err != nil {
		return "", nil, err
	}
	names, err := g.runEnv(ctx, env, "diff", "--cached", "--name-only", "-z", "--no-ext-diff", base)
	if err != nil {
		return "", nil, err
	}
	for _, f := range strings.Split(names, "\x00") {
		if f != "" {
			files = append(files, f)
		}
	}
	diff, err = g.runEnv(ctx, env, "diff", "--cached", "--no-color", "--no-ext-diff", "--no-textconv", base)
	return diff, files, err
}

// PushOptions configures Push.
type PushOptions struct {
	// Header is an HTTP header sent only to URL's scheme and host, such as
	// "Authorization: Basic ...". It goes to git through environment
	// config, so it never appears in a process list.
	Header string
	// Protocol is the one transport allowed (default "https"); tests use
	// "file".
	Protocol string
}

// Push pushes sha to refs/heads/branch at url. Hooks stay off and only
// the one transport is allowed; redirects are not followed, so the header
// cannot be sent anywhere else. It is the only git call that uses the
// network, so it gets the proxy variables, with a login if they have one.
func (g Git) Push(ctx context.Context, url, sha, branch string, o PushOptions) (string, error) {
	proto := o.Protocol
	if proto == "" {
		proto = "https"
	}
	args := append(append([]string{"-C", g.Dir}, safeConfig...),
		"-c", "protocol."+proto+".allow=always",
		"-c", "http.followRedirects=false",
		"-c", "push.recurseSubmodules=no",
		"push", "--porcelain", "--no-verify", url, sha+":refs/heads/"+branch)
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Env = append(policy.CommandEnv(policy.ProxyVars), "GIT_CONFIG_NOSYSTEM=1", "GIT_ATTR_NOSYSTEM=1", "GIT_OPTIONAL_LOCKS=0")
	if o.Header != "" {
		key := "http.extraHeader"
		if scheme, rest, ok := strings.Cut(url, "://"); ok {
			host, _, _ := strings.Cut(rest, "/")
			key = "http." + scheme + "://" + host + "/.extraHeader"
		}
		cmd.Env = append(cmd.Env, "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0="+key, "GIT_CONFIG_VALUE_0="+o.Header)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String() + "\n" + stdout.String())
		if o.Header != "" {
			msg = strings.ReplaceAll(msg, o.Header, "[header]")
		}
		for _, n := range policy.ProxyVars {
			if v := os.Getenv(n); strings.Contains(v, "@") {
				msg = strings.ReplaceAll(msg, v, "[proxy]")
			}
		}
		return "", fmt.Errorf("git push %s: %w: %s", branch, err, msg)
	}
	return strings.TrimSpace(stdout.String()), nil
}
