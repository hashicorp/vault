// Copyright IBM Corp. 2026
// SPDX-License-Identifier: BUSL-1.1

package github

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"
)

const (
	failureMaxTests       = 10
	failureMaxLines       = 15
	failureMaxLineBytes   = 400
	failureMaxEvent       = 16 * 1024 * 1024
	failureMaxLog         = 256 * 1024 * 1024
	failureStepHeader     = "##[group]Run # Vault Go failure details"
	failureComplete       = "vault-failure-details-complete"
	failurePackageTimeout = "Package timeout"
)

var (
	failureANSI      = regexp.MustCompile("\x1b\\[[0-?]*[ -/]*[@-~]")
	failureTimestamp = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\S+Z ?`)
	failurePanic     = regexp.MustCompile(`^\s*(?:panic:|fatal error:|WARNING: DATA RACE)`)
	failureTimeout   = regexp.MustCompile(`^panic: test timed out after \S+$`)
	failureSource    = regexp.MustCompile(`\.go:\d+:`)
	failureAssertion = regexp.MustCompile(`^\s*Error:`)
	failureTrace     = regexp.MustCompile(`^\s*Error Trace:`)
)

// RenderFailureDetailsReq selects diagnostics for failures already in a summary.
type RenderFailureDetailsReq struct {
	Summary  string
	Events   string
	Manifest string
	RunID    string
	Attempt  string
	JobURL   string
}

// RenderFailureDetailsRes contains bounded log output and its report counts.
type RenderFailureDetailsRes struct {
	Report   string `json:"report"`
	Reported int    `json:"reported"`
	Omitted  int    `json:"omitted"`
}

type failureManifest struct {
	Version int             `json:"version"`
	Run     string          `json:"run"`
	Attempt string          `json:"attempt"`
	JobURL  string          `json:"job_url"`
	Summary string          `json:"summary"`
	Entries []*failureEntry `json:"entries"`
}

type failureEntry struct {
	Row    string `json:"row"`
	Marker string `json:"marker"`
	SHA256 string `json:"sha256"`
}

type failureKey struct{ pkg, test string }

type failureRow struct {
	key failureKey
	row string
}

type failureAttempt struct {
	verdict  string
	tail     []string
	excerpt  []string
	priority int
	count    int
}

func (a *failureAttempt) output(text string) {
	for _, raw := range strings.Split(text, "\n") {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		line := safeFailureLine(strings.TrimSuffix(raw, "\r"))
		a.count++
		a.tail = append(a.tail, line)
		if len(a.tail) > failureMaxLines {
			a.tail = a.tail[1:]
		}
		priority := 0
		switch {
		case failureTimeout.MatchString(line):
			priority = 4
		case failurePanic.MatchString(line):
			priority = 3
		case failureAssertion.MatchString(line):
			priority = 2
		case failureTrace.MatchString(line):
			priority = 1
		}
		// An actual assertion supersedes even a long Error Trace; source locations
		// alone also occur in t.Log output and must not freeze the excerpt.
		if priority > a.priority {
			a.excerpt, a.priority = []string{line}, priority
		} else if a.priority > 0 && len(a.excerpt) < failureMaxLines {
			a.excerpt = append(a.excerpt, line)
		}
	}
}

func (a *failureAttempt) lines() []string {
	if len(a.excerpt) > 0 {
		return a.excerpt
	}
	// Plain errors and t.Log output share the same source prefix. Do not guess
	// between locations or use a truncated tail that may have lost the error.
	if a.count > len(a.tail) {
		return nil
	}
	source := -1
	for i, line := range a.tail {
		if failureSource.MatchString(line) {
			if source >= 0 {
				return nil
			}
			source = i
		}
	}
	if source < 0 {
		return nil
	}
	return a.tail[source:]
}

// Run writes a manifest without raw test output and relabels package-only timeouts.
// It never changes test selection or invents a failing test from a timeout dump.
func (r *RenderFailureDetailsReq) Run(ctx context.Context) (*RenderFailureDetailsRes, error) {
	if r == nil || r.Summary == "" || r.Events == "" || r.Manifest == "" {
		return nil, errors.New("summary, events and manifest paths are required")
	}
	slog.DebugContext(ctx, "removing stale failure manifest", "path", r.Manifest)
	if err := os.Remove(r.Manifest); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("removing stale failure manifest: %w", err)
	}
	slog.DebugContext(ctx, "reading failure summary", "path", r.Summary)
	content, err := os.ReadFile(r.Summary)
	if err != nil {
		return nil, fmt.Errorf("reading failure summary: %w", err)
	}
	rows, err := selectFailureRows(string(content))
	if err != nil {
		return nil, err
	}
	res := &RenderFailureDetailsRes{Omitted: len(rows)}
	selected := rows[:min(len(rows), failureMaxTests)]
	attempts, err := collectFailureAttempts(ctx, selected, r.Events)
	if err != nil {
		return nil, err
	}
	manifest := &failureManifest{
		Version: 2, Run: r.RunID, Attempt: r.Attempt, JobURL: r.JobURL,
		Summary: filepath.Base(r.Summary),
	}
	summary := string(content)
	var report strings.Builder
	for _, row := range selected {
		attempt := attempts[row.key]
		if attempt == nil || attempt.verdict != "fail" || attempt.count == 0 {
			slog.WarnContext(ctx, "no final-attempt output; keeping job link",
				"package", row.key.pkg, "test", row.key.test)
			continue
		}
		if row.key.test == "-" && attempt.priority != 4 {
			slog.WarnContext(ctx, "no package timeout; keeping job link", "package", row.key.pkg)
			continue
		}
		lines := attempt.lines()
		if len(lines) == 0 {
			slog.WarnContext(ctx, "ambiguous or truncated output; keeping original job link")
			continue
		}
		name := row.key.test
		text := row.row
		if name == "-" {
			fields := strings.Split(text, "|")
			fields[3] = " " + failurePackageTimeout + " "
			text = strings.Join(fields, "|")
			summary = strings.Replace(summary, row.row, text, 1)
			name = failurePackageTimeout
		}
		marker, err := failureToken()
		if err != nil {
			return nil, err
		}
		entry := &failureEntry{
			Row: text, Marker: "vault-failure-entry:" + marker,
			SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte("  "+lines[0]))),
		}
		fmt.Fprintln(&report, safeFailureLine(row.key.pkg+"."+name))
		fmt.Fprintln(&report, entry.Marker)
		for _, line := range lines {
			fmt.Fprintln(&report, "  "+line)
		}
		if omitted := attempt.count - len(lines); omitted > 0 {
			fmt.Fprintf(&report, "  [%d other output lines omitted]\n", omitted)
		}
		manifest.Entries = append(manifest.Entries, entry)
		res.Reported++
		res.Omitted--
	}
	if res.Reported == 0 {
		res.Report = "No test error excerpts to add; existing failure reporting is unchanged.\n"
		return res, nil
	}
	if r.RunID == "" || r.Attempt == "" || r.JobURL == "" {
		return nil, errors.New("run ID, run attempt and job URL are required for failure details")
	}
	if res.Omitted > 0 {
		fmt.Fprintf(&report, "%d more failing tests or packages without excerpts; use their original job links.\n", res.Omitted)
	}
	fmt.Fprintln(&report, failureComplete)
	res.Report = report.String()
	data, err := json.Marshal(manifest)
	if err != nil {
		return nil, fmt.Errorf("encoding failure manifest: %w", err)
	}
	if summary != string(content) {
		if err := writeFailureFile(ctx, r.Summary, []byte(summary)); err != nil {
			return nil, err
		}
	}
	if err := writeFailureFile(ctx, r.Manifest, data); err != nil {
		return nil, err
	}
	return res, nil
}

// ToJSON encodes the report for local inspection.
func (r *RenderFailureDetailsRes) ToJSON() ([]byte, error) { return json.Marshal(r) }

// ToTable returns the diagnostic text without changing its line positions.
func (r *RenderFailureDetailsRes) ToTable() string { return r.Report }

func selectFailureRows(summary string) ([]*failureRow, error) {
	var named, packages []*failureRow
	seen := map[failureKey]bool{}
	namedPackages := map[string]bool{}
	for _, text := range strings.SplitAfter(summary, "\n") {
		if text == "" {
			continue
		}
		fields := strings.Split(text, "|")
		if len(fields) != 8 {
			return nil, errors.New("unexpected summary row format; retaining original links")
		}
		key := failureKey{strings.TrimSpace(fields[2]), strings.TrimSpace(fields[3])}
		if key.test == failurePackageTimeout {
			key.test = "-"
		}
		if seen[key] {
			return nil, errors.New("duplicate failure in summary")
		}
		seen[key] = true
		row := &failureRow{key: key, row: text}
		if key.test == "-" {
			packages = append(packages, row)
		} else {
			named = append(named, row)
			namedPackages[key.pkg] = true
		}
	}
	for _, row := range packages {
		if !namedPackages[row.key.pkg] {
			named = append(named, row)
		}
	}
	return named, nil
}

func collectFailureAttempts(ctx context.Context, rows []*failureRow, path string) (map[failureKey]*failureAttempt, error) {
	attempts := map[failureKey]*failureAttempt{}
	if len(rows) == 0 {
		return attempts, nil
	}
	selected := map[failureKey]bool{}
	for _, row := range rows {
		selected[row.key] = true
	}
	slog.DebugContext(ctx, "reading Go test events", "path", path)
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("opening test events: %w", err)
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 4096), failureMaxEvent)
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var event *struct {
			Package string
			Test    string
			Action  string
			Output  *string
		}
		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
			return nil, fmt.Errorf("decoding test event: %w", err)
		}
		if event == nil {
			return nil, errors.New("invalid null test event")
		}
		key := failureKey{event.Package, event.Test}
		if key.test == "" || selected[failureKey{key.pkg, "-"}] {
			key.test = "-"
		}
		if !selected[key] {
			continue
		}
		packageOnly := key.test == "-"
		if attempts[key] == nil || (!packageOnly && event.Action == "run") ||
			(packageOnly && event.Action == "start") {
			attempts[key] = &failureAttempt{}
		}
		switch event.Action {
		case "output":
			if event.Output == nil {
				return nil, errors.New("test output must be a string")
			}
			// A package timeout may be tagged with a passing parallel subtest.
			attempts[key].output(*event.Output)
		case "pass", "fail":
			if !packageOnly || event.Test == "" {
				attempts[key].verdict = event.Action
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("reading test events (maximum event size %d): %w", failureMaxEvent, err)
	}
	return attempts, nil
}

func safeFailureLine(text string) string {
	text = strings.Map(func(r rune) rune {
		if r < 32 || (r >= 127 && r <= 159) || (r >= 0x202a && r <= 0x202e) ||
			(r >= 0x2066 && r <= 0x2069) {
			return ' '
		}
		return r
	}, failureANSI.ReplaceAllString(text, ""))
	const suffix = " [truncated]"
	if len(text) > failureMaxLineBytes {
		text = text[:failureMaxLineBytes-len(suffix)]
		for !utf8.ValidString(text) {
			text = text[:len(text)-1]
		}
		text += suffix
	}
	return text
}

func failureToken() (string, error) {
	var bytes [16]byte
	if _, err := rand.Read(bytes[:]); err != nil {
		return "", fmt.Errorf("generating failure marker: %w", err)
	}
	return fmt.Sprintf("%x", bytes), nil
}

func writeFailureFile(ctx context.Context, path string, data []byte) error {
	slog.DebugContext(ctx, "atomically writing failure report file", "path", path)
	file, err := os.CreateTemp(filepath.Dir(path), ".failure-details-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err := file.Write(data); err != nil {
		file.Close()
		return fmt.Errorf("writing %s: %w", path, err)
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}
