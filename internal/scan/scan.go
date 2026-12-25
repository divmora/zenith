// Package scan keeps the findings of a scan: it checks what the model
// reports against the files, copies the evidence itself, gives each finding
// a fingerprint, and recognises findings that are already known.
package scan

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/divmora/zenith/internal/policy"
	"github.com/divmora/zenith/internal/secrets"
	"github.com/divmora/zenith/internal/tools"
	"github.com/divmora/zenith/pkg/protocol"
)

const (
	maxLines     = 40       // of evidence
	maxLineChars = 500      // of one line of evidence
	maxTitle     = 120      // characters
	maxText      = 6000     // bytes of a description, fix or check
	maxFile      = 10 << 20 // like read_file
	maxListed    = 200      // known findings shown to the model
)

// ErrLimit means the scan already has as many findings as it may report.
var ErrLimit = errors.New("the scan's limit on findings is reached")

// entry is a finding that new ones are compared with.
type entry struct {
	id    string // K1 for known ones, F1 for new ones: what the model sees
	title string
	path  string
	// The lines the finding is at now; 0 when its code isn't there anymore.
	start, end  int
	fingerprint string
}

// Book holds the findings of one scan.
type Book struct {
	ws       *policy.Workspace
	max      int
	known    []protocol.Finding
	entries  []entry // known, then new
	findings []protocol.Finding
	files    map[string]*file
}

// New starts a book. known are findings from earlier scans; they are looked
// up in the current files, so it doesn't matter if their lines have moved.
func New(ws *policy.Workspace, known []protocol.Finding, maxFindings int) *Book {
	b := &Book{ws: ws, max: maxFindings, known: known, files: map[string]*file{}}
	for i, k := range known {
		e := entry{id: fmt.Sprintf("K%d", i+1), title: oneLine(k.Title), path: k.Path, fingerprint: k.Fingerprint}
		if f, err := b.file(k.Path); err == nil {
			e.path = f.path
			e.start, e.end = f.locate(k)
		}
		b.entries = append(b.entries, e)
	}
	return b
}

// Findings returns the new findings so far.
func (b *Book) Findings() []protocol.Finding { return b.findings }

// Full reports whether the limit on findings is reached.
func (b *Book) Full() bool { return len(b.findings) >= b.max }

// KnownList describes the known findings to the model, one per line, and
// says how many it left out.
func (b *Book) KnownList() (list string, more int) {
	var lines []string
	for i, k := range b.known[:min(len(b.known), maxListed)] {
		e := b.entries[i]
		where := e.path
		if e.start > 0 {
			where += ":" + strconv.Itoa(e.start)
		}
		lines = append(lines, fmt.Sprintf("- %s [%s] %s: %s", e.id, k.Category, where, e.title))
	}
	return strings.Join(lines, "\n"), len(b.known) - len(lines)
}

// NewList describes the findings of this scan, one per line.
func (b *Book) NewList() string {
	var lines []string
	for i, f := range b.findings {
		lines = append(lines, fmt.Sprintf("- F%d [%s] %s:%d: %s", i+1, f.Category, f.Path, f.StartLine, f.Title))
	}
	return strings.Join(lines, "\n")
}

// Add checks a reported finding and keeps it. The error is for the model:
// what to correct, or that the problem is already known.
func (b *Book) Add(in tools.FindingInput) (*protocol.Finding, error) {
	if b.Full() {
		return nil, ErrLimit
	}
	f := protocol.Finding{
		Title:        oneLine(in.Title),
		Description:  clip(in.Description),
		SuggestedFix: clip(in.SuggestedFix),
		HowToCheck:   clip(in.HowToCheck),
	}
	var err error
	if f.Category, err = oneOf("category", in.Category, protocol.Categories()); err != nil {
		return nil, err
	}
	if f.Severity, err = oneOf("severity", in.Severity, protocol.Severities()); err != nil {
		return nil, err
	}
	if f.Confidence, err = oneOf("confidence", in.Confidence, protocol.Confidences()); err != nil {
		return nil, err
	}
	for _, t := range []struct{ name, text string }{
		{"title", f.Title}, {"description", f.Description}, {"suggested_fix", f.SuggestedFix}, {"how_to_check", f.HowToCheck},
	} {
		if t.text == "" {
			return nil, fmt.Errorf("%s is required", t.name)
		}
	}
	if n := utf8.RuneCountInString(f.Title); n > maxTitle {
		return nil, fmt.Errorf("title is %d characters; keep it to %d and put the rest in the description", n, maxTitle)
	}

	src, err := b.file(in.Path)
	if err != nil {
		return nil, err
	}
	start, end, err := src.trim(in.StartLine, in.EndLine)
	if err != nil {
		return nil, err
	}
	f.Path, f.StartLine, f.EndLine = src.path, start, end
	lines := src.evidence(start, end, in.ContainsSecret)
	if !strings.ContainsFunc(strings.Join(lines, ""), func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) {
		return nil, fmt.Errorf("%s:%d-%d holds no code that shows the problem; point at the lines that do", src.path, start, end)
	}

	// Another finding on the same lines is probably the same problem in
	// other words, so the model has to say when it isn't.
	base := baseFingerprint(src.path, f.Category, lines)
	// Which one of the identical pieces of code in the file it is.
	nth := 1 + slices.Index(src.starts(pieces{f.Category, end - start, in.ContainsSecret})[base], start)
	different := strings.FieldsFunc(strings.ToUpper(in.DifferentFrom), func(r rune) bool { return r == ',' || unicode.IsSpace(r) })
	taken := map[string]bool{}
	for _, e := range b.entries {
		taken[e.fingerprint] = true
		same := e.fingerprint == fingerprint(base, nth, 0)
		overlaps := e.path == src.path && e.start > 0 && e.start <= end && start <= e.end
		if (same || overlaps) && !slices.Contains(different, e.id) {
			return nil, fmt.Errorf("not recorded: these lines already have finding %s, %q. If yours is the same problem, go on without reporting it. "+
				"If it is a different problem, report it again with different_from set to %q (plus any IDs you gave before)", e.id, e.title, e.id)
		}
	}
	for other := 0; f.Fingerprint == "" || taken[f.Fingerprint]; other++ {
		f.Fingerprint = fingerprint(base, nth, other)
	}

	evidence := make([]string, len(lines))
	for i, l := range lines {
		evidence[i] = cut(l, maxLineChars)
	}
	f.Evidence = strings.Join(evidence, "\n")
	// The model was told not to quote secrets; make sure of it.
	for _, l := range src.raw[start-1 : end] {
		for _, v := range secrets.LineValues(src.path, l, in.ContainsSecret) {
			if len(v) < 4 {
				continue
			}
			for _, t := range []*string{&f.Title, &f.Description, &f.SuggestedFix, &f.HowToCheck} {
				*t = strings.ReplaceAll(*t, v, secrets.Redacted)
			}
		}
	}
	b.findings = append(b.findings, f)
	b.entries = append(b.entries, entry{id: fmt.Sprintf("F%d", len(b.findings)), title: f.Title,
		path: f.Path, start: start, end: end, fingerprint: f.Fingerprint})
	return &f, nil
}

// file is a source file, as it is and with its secrets masked.
type file struct {
	path   string // relative, with slashes
	raw    []string
	masked []string
	hidden []string // with every value masked; made when first needed
	index  map[pieces]map[string][]int
}

// pieces are all runs of size+1 lines of a file, as evidence for a category.
type pieces struct {
	category protocol.Category
	size     int
	secret   bool
}

func (b *Book) file(path string) (*file, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("path is required")
	}
	abs, rel, err := b.ws.Resolve(path, false)
	if err != nil {
		return nil, err
	}
	rel = filepath.ToSlash(rel)
	if f, ok := b.files[rel]; ok {
		return f, nil
	}
	if policy.InGitDir(rel) {
		return nil, fmt.Errorf("%s is not part of the repository's files", rel)
	}
	fi, err := os.Stat(abs)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil, fmt.Errorf("%s does not exist", rel)
	case err != nil:
		return nil, err
	case !fi.Mode().IsRegular():
		return nil, fmt.Errorf("%s is not a file", rel)
	case fi.Size() > maxFile:
		return nil, fmt.Errorf("%s is too large (%d bytes)", rel, fi.Size())
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return nil, err
	}
	if bytes.IndexByte(data[:min(len(data), 8000)], 0) >= 0 {
		return nil, fmt.Errorf("%s looks like a binary file", rel)
	}
	text := strings.TrimSuffix(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	f := &file{path: rel, raw: strings.Split(text, "\n"), masked: secrets.MaskLines(rel, text)}
	b.files[rel] = f
	return f, nil
}

// trim checks a line range and leaves out blank lines at its ends.
func (f *file) trim(start, end int) (int, int, error) {
	if end == 0 {
		end = start
	}
	if start < 1 || end < start || end > len(f.raw) {
		return 0, 0, fmt.Errorf("lines %d-%d are not in %s, which has %d lines", start, end, f.path, len(f.raw))
	}
	for start < end && f.blank(start) {
		start++
	}
	for end > start && f.blank(end) {
		end--
	}
	if n := end - start + 1; n > maxLines {
		return 0, 0, fmt.Errorf("%d lines are too many; point at the smallest range that shows the problem, at most %d lines", n, maxLines)
	}
	return start, end, nil
}

func (f *file) blank(line int) bool { return strings.TrimSpace(f.raw[line-1]) == "" }

// evidence returns the masked lines (not a copy); secret hides every value.
func (f *file) evidence(start, end int, secret bool) []string {
	if !secret {
		return f.masked[start-1 : end]
	}
	if f.hidden == nil {
		f.hidden = make([]string, len(f.masked))
		for i, l := range f.masked {
			f.hidden[i] = secrets.MaskAll(l)
		}
	}
	return f.hidden[start-1 : end]
}

// starts returns where code with each base fingerprint starts, in order.
func (f *file) starts(p pieces) map[string][]int {
	if m, ok := f.index[p]; ok {
		return m
	}
	m := map[string][]int{}
	for s := 1; s+p.size <= len(f.raw); s++ {
		if !f.blank(s) {
			base := baseFingerprint(f.path, p.category, f.evidence(s, s+p.size, p.secret))
			m[base] = append(m[base], s)
		}
	}
	if f.index == nil {
		f.index = map[pieces]map[string][]int{}
	}
	f.index[p] = m
	return m
}

// locate finds the lines a known finding is at now, by its fingerprint.
func (f *file) locate(k protocol.Finding) (start, end int) {
	base, nth, ok := parseFingerprint(k.Fingerprint)
	size := k.EndLine - k.StartLine
	if !ok || size < 0 || size >= maxLines {
		return 0, 0
	}
	for _, secret := range []bool{false, true} {
		if at := f.starts(pieces{k.Category, size, secret})[base]; len(at) > 0 {
			// Fewer than before when an earlier copy of the code is gone.
			start = at[min(nth, len(at))-1]
			return start, start + size
		}
	}
	return 0, 0
}

// A fingerprint is "v1-<hash>-<occurrence>-<other>": the hash of path,
// category and code, which one of the identical pieces of code in the file
// it is, and a counter for different problems in the same code. Another way
// to compute it needs another version, so consumers can tell them apart.
const fingerprintVersion = "v1"

func baseFingerprint(path string, c protocol.Category, lines []string) string {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%s\x00%s\x00", path, c)
	for _, l := range lines {
		if l = strings.Join(strings.Fields(l), " "); l != "" {
			_, _ = fmt.Fprintf(h, "%s\n", l)
		}
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

func fingerprint(base string, occurrence, other int) string {
	return fmt.Sprintf("%s-%s-%d-%d", fingerprintVersion, base, occurrence, other)
}

func parseFingerprint(s string) (base string, occurrence int, ok bool) {
	p := strings.Split(s, "-")
	if len(p) != 4 || p[0] != fingerprintVersion {
		return "", 0, false
	}
	n, err := strconv.Atoi(p[2])
	return p[1], n, err == nil && n > 0
}

// ParseKnown reads known findings: a JSON array of findings, or the result
// of an earlier scan. Only the fields zenith needs have to be there.
func ParseKnown(data []byte) ([]protocol.Finding, error) {
	data = bytes.TrimSpace(data)
	var out []protocol.Finding
	if bytes.HasPrefix(data, []byte("{")) {
		var res protocol.Result
		if err := json.Unmarshal(data, &res); err != nil {
			return nil, err
		}
		out = res.Findings
	} else if err := json.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	for i, f := range out {
		if f.Fingerprint == "" || f.Path == "" || f.Title == "" {
			return nil, fmt.Errorf("finding %d needs a fingerprint, a path and a title", i+1)
		}
	}
	return out, nil
}

func oneOf[T ~string](name, got string, want []T) (T, error) {
	v := T(strings.ToLower(strings.TrimSpace(got)))
	if slices.Contains(want, v) {
		return v, nil
	}
	names := make([]string, len(want))
	for i, w := range want {
		names[i] = string(w)
	}
	return "", fmt.Errorf("%s %q is not one of %s", name, got, strings.Join(names, ", "))
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func clip(s string) string { return cut(strings.TrimSpace(s), maxText) }

// cut shortens s to at most n bytes without splitting a character.
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + " [cut]"
}
