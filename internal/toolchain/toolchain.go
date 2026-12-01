// Package toolchain knows which language toolchains exist where zenith
// runs, so the agent is told what it can't run, and the result says which
// changed files no check could have covered (issues #14 and #19).
package toolchain

import (
	"os/exec"
	"path"
	"sort"
	"strings"
)

// Lang is a language and the commands that run it.
type Lang struct {
	Name string
	Exts []string
	Bins []string // any one is enough
}

// Langs are the languages zenith knows about.
var Langs = []Lang{
	{"Go", []string{".go"}, []string{"go"}},
	{"Node.js", []string{".js", ".mjs", ".cjs", ".jsx", ".ts", ".tsx", ".mts", ".cts"}, []string{"node", "bun", "deno"}},
	{"Python", []string{".py"}, []string{"python3", "python"}},
	{"PHP", []string{".php"}, []string{"php"}},
	{"Ruby", []string{".rb"}, []string{"ruby"}},
	{"Rust", []string{".rs"}, []string{"cargo", "rustc"}},
	{"Java", []string{".java"}, []string{"java", "javac"}},
	{"Kotlin", []string{".kt", ".kts"}, []string{"kotlinc", "gradle"}},
	{".NET", []string{".cs", ".fs", ".vb"}, []string{"dotnet"}},
	{"Swift", []string{".swift"}, []string{"swift"}},
	{"Elixir", []string{".ex", ".exs"}, []string{"elixir", "mix"}},
}

// lookPath is replaced in tests.
var lookPath = exec.LookPath

// Has reports whether one of the language's commands is on PATH.
func (l Lang) Has() bool {
	for _, b := range l.Bins {
		if _, err := lookPath(b); err == nil {
			return true
		}
	}
	return false
}

// ForFile returns the language of a path, if zenith knows it.
func ForFile(p string) (Lang, bool) {
	ext := strings.ToLower(path.Ext(p))
	for _, l := range Langs {
		for _, e := range l.Exts {
			if e == ext {
				return l, true
			}
		}
	}
	return Lang{}, false
}

// Uncovered returns the files in a language whose toolchain is missing.
func Uncovered(files []string) []string {
	have := map[string]bool{}
	var out []string
	for _, f := range files {
		l, ok := ForFile(f)
		if !ok {
			continue
		}
		h, seen := have[l.Name]
		if !seen {
			h = l.Has()
			have[l.Name] = h
		}
		if !h {
			out = append(out, f)
		}
	}
	return out
}

// Missing returns the names of the languages in files whose toolchain is
// missing, sorted.
func Missing(files []string) []string {
	set := map[string]bool{}
	for _, f := range Uncovered(files) {
		l, _ := ForFile(f)
		set[l.Name] = true
	}
	out := make([]string, 0, len(set))
	for n := range set {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// Note tells the agent which toolchains it can and can't use.
func Note() string {
	var have, missing []string
	for _, l := range Langs {
		if l.Has() {
			have = append(have, l.Name)
		} else {
			missing = append(missing, l.Name)
		}
	}
	if len(have) == 0 {
		have = []string{"none of the common ones"}
	}
	s := "Language toolchains found in this environment: " + strings.Join(have, ", ") + "."
	if len(missing) > 0 {
		s += " Not found: " + strings.Join(missing, ", ") + ". You cannot build, run or test code in a missing language here: " +
			"don't plan or claim checks that need one. If the task needs changes in such a language, keep them minimal and " +
			"say in your summary that they could not be checked."
	}
	return s
}
