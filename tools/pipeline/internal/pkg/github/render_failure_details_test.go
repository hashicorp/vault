// Copyright IBM Corp. 2026
// SPDX-License-Identifier: BUSL-1.1

package github

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
)

const failureTestURL = "https://github.com/hashicorp/vault-enterprise/actions/runs/123/job/456"

type failureTestEvent struct {
	Package string
	Test    string `json:",omitempty"`
	Action  string
	Output  string `json:",omitempty"`
}

func failureTestRow(pkg, test string) string {
	return fmt.Sprintf("| standard | %s | %s | 0.1 | 1 | [view test results :scroll:](%s) |\n", pkg, test, failureTestURL)
}

func failureTestAttempt(pkg, test, verdict, output string) []*failureTestEvent {
	return []*failureTestEvent{
		{Package: pkg, Test: test, Action: "run"},
		{Package: pkg, Test: test, Action: "output", Output: output},
		{Package: pkg, Test: test, Action: verdict},
	}
}

func failureTestRequest(t *testing.T, summary string, events []*failureTestEvent) *RenderFailureDetailsReq {
	t.Helper()
	root := t.TempDir()
	req := &RenderFailureDetailsReq{
		Summary: filepath.Join(root, "failure-summary-test.md"), Events: filepath.Join(root, "events.jsonl"),
		Manifest: filepath.Join(root, "failure-details-test.json"), RunID: "123", Attempt: "1", JobURL: failureTestURL,
	}
	require.NoError(t, os.WriteFile(req.Summary, []byte(summary), 0o600))
	var content strings.Builder
	for _, event := range events {
		data, err := json.Marshal(event)
		require.NoError(t, err)
		content.Write(data)
		content.WriteByte('\n')
	}
	require.NoError(t, os.WriteFile(req.Events, []byte(content.String()), 0o600))
	return req
}

func readFailureManifest(t *testing.T, path string) *failureManifest {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	var manifest failureManifest
	require.NoError(t, json.Unmarshal(data, &manifest))
	return &manifest
}

// TestRenderFailureDetails_NoisySetup keeps explicit diagnostics after setup
// noise and retains job links when unmarked messages cannot be distinguished.
func TestRenderFailureDetails_NoisySetup(t *testing.T) {
	t.Parallel()
	var setup strings.Builder
	for i := range 50 {
		fmt.Fprintf(&setup, "    test.go:%d: setting up fixture %d\n", i+1, i)
	}
	for name, tc := range map[string]struct {
		text     string
		first    string
		want     string
		fallback bool
	}{
		"assertion": {
			"    test.go:99:\n        Error Trace: test.go:99\n        Error: Not equal:\n        expected: 1\n        actual: 4\n",
			"        Error: Not equal:", "actual: 4", false,
		},
		"long assertion trace": {
			"        Error Trace: first.go:1\n" + strings.Repeat("        caller.go:10:\n", 30) +
				"        Error: expected a useful error\n",
			"        Error: expected a useful error", "expected a useful error", false,
		},
		"plain t.Error": {
			"    test.go:99: expected 1, got 4\n--- FAIL: TestA (0.01s)\n",
			"", "", true,
		},
		"assertion followed by cleanup": {
			"        Error: Not equal:\n        expected: 1\n        actual: 4\n" +
				strings.Repeat("    cleanup.go:1: cleaning up\n", 50),
			"        Error: Not equal:", "actual: 4", false,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			req := failureTestRequest(t, failureTestRow("pkg", "TestA"),
				failureTestAttempt("pkg", "TestA", "fail", setup.String()+tc.text))
			res, err := req.Run(context.Background())
			require.NoError(t, err)
			if tc.fallback {
				require.Zero(t, res.Reported)
				require.Equal(t, 1, res.Omitted)
				require.NoFileExists(t, req.Manifest)
				summary, err := os.ReadFile(req.Summary)
				require.NoError(t, err)
				require.Equal(t, failureTestRow("pkg", "TestA"), string(summary))
				return
			}
			require.Contains(t, res.Report, tc.want)
			require.NotContains(t, res.Report, "setting up fixture")
			entry := readFailureManifest(t, req.Manifest).Entries[0]
			require.Contains(t, res.Report, entry.Marker+"\n  "+tc.first+"\n")
			require.Equal(t, 1, res.Reported)
			require.Equal(t, 0, res.Omitted)
			data, err := res.ToJSON()
			require.NoError(t, err)
			require.True(t, json.Valid(data))
			require.Equal(t, res.Report, res.ToTable())
		})
	}
}

// TestRenderFailureDetails_PlainCleanup refuses to replace job links with
// ambiguous source-prefixed messages or a tail that may have lost the error.
func TestRenderFailureDetails_PlainCleanup(t *testing.T) {
	t.Parallel()
	const diagnostic = "    file_test.go:9: expected 1, got 4\n"
	const trailer = "--- FAIL: TestA (0.01s)\n"
	for name, text := range map[string]string{
		"short cleanup":            diagnostic + "    cleanup.go:12: closing fixture\n" + trailer,
		"cleanup mentioning Error": diagnostic + "    cleanup.go:12: Error: closing fixture\n" + trailer,
		"cleanup mentioning trace": diagnostic + "    cleanup.go:12: Error Trace: closing fixture\n" + trailer,
		"cleanup mentioning panic": diagnostic + "    cleanup.go:12: panic: expected cleanup error\n" + trailer,
		"cleanup mentioning race":  diagnostic + "    cleanup.go:12: WARNING: DATA RACE was not observed\n" + trailer,
		"long cleanup":             diagnostic + strings.Repeat("    cleanup.go:12: closing fixture\n", 40) + trailer,
		"long unprefixed cleanup":  diagnostic + strings.Repeat("closing fixture\n", 40) + trailer,
		"short setup":              "    setup.go:1: preparing fixture\n" + diagnostic + trailer,
		"long setup":               strings.Repeat("    setup.go:1: preparing fixture\n", 40) + diagnostic + trailer,
		"no diagnostic":            "=== RUN   TestA\n" + trailer,
		"no source":                "application log\n" + trailer,
		"over line limit":          diagnostic + strings.Repeat("context\n", failureMaxLines-1) + trailer,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			row := failureTestRow("pkg", "TestA")
			req := failureTestRequest(t, row, failureTestAttempt("pkg", "TestA", "fail", text))
			res, err := req.Run(context.Background())
			require.NoError(t, err)
			require.Zero(t, res.Reported)
			require.Equal(t, 1, res.Omitted)
			require.NoFileExists(t, req.Manifest)
			require.NotContains(t, res.Report, "vault-failure-entry:")
			summary, err := os.ReadFile(req.Summary)
			require.NoError(t, err)
			require.Equal(t, row, string(summary))
		})
	}
}

// TestRenderFailureDetails_Headlines keeps real standalone diagnostics ahead of
// source-prefixed setup and cleanup messages that merely mention error markers.
func TestRenderFailureDetails_Headlines(t *testing.T) {
	t.Parallel()
	for name, headline := range map[string]string{
		"assertion": "        Error: expected 1, got 4",
		"trace":     "        Error Trace: file_test.go:9",
		"panic":     "panic: deliberate failure",
		"fatal":     "fatal error: all goroutines are asleep - deadlock!",
		"race":      "WARNING: DATA RACE",
		"timeout":   "panic: test timed out after 50m0s",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			output := strings.Repeat("setup.go:1: panic: expected setup condition\n", 30) +
				headline + "\nframe\n" + strings.Repeat("cleanup.go:2: panic: expected cleanup condition\n", 30)
			req := failureTestRequest(t, failureTestRow("pkg", "TestA"), failureTestAttempt("pkg", "TestA", "fail", output))
			res, err := req.Run(context.Background())
			require.NoError(t, err)
			require.Equal(t, 1, res.Reported)
			entry := readFailureManifest(t, req.Manifest).Entries[0]
			require.Contains(t, res.Report, entry.Marker+"\n  "+headline+"\n")
			require.NotContains(t, res.Report, "expected setup condition")
		})
	}
}

// TestRenderFailureDetails_PlainContext still links short, single-location
// failures, including the demo, without treating earlier retries as ambiguity.
func TestRenderFailureDetails_PlainContext(t *testing.T) {
	t.Parallel()
	const diagnostic = "    identity_store_test.go:267: intentional failure\n"
	for name, text := range map[string]string{
		"simple":        "=== RUN   TestIdentity\n" + diagnostic + "--- FAIL: TestIdentity (0.04s)\n",
		"multiline":     diagnostic + "        expected: 1\n        actual: 4\n",
		"at line limit": diagnostic + strings.Repeat("context\n", failureMaxLines-2) + "--- FAIL: TestIdentity (0.04s)\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			events := failureTestAttempt("pkg", "TestIdentity", "fail", strings.Repeat("setup.go:1: old output\n", 30))
			events = append(events, failureTestAttempt("pkg", "TestIdentity", "fail", text)...)
			req := failureTestRequest(t, failureTestRow("pkg", "TestIdentity"), events)
			res, err := req.Run(context.Background())
			require.NoError(t, err)
			require.Equal(t, 1, res.Reported)
			entry := readFailureManifest(t, req.Manifest).Entries[0]
			require.Contains(t, res.Report, entry.Marker+"\n  "+diagnostic)
			require.NotContains(t, res.Report, "old output")
		})
	}
}

// TestRenderFailureDetails_MixedConfidence preserves ambiguous rows while still
// resolving explicit assertion, panic and package-timeout diagnostics.
func TestRenderFailureDetails_MixedConfidence(t *testing.T) {
	t.Parallel()
	ambiguous := failureTestRow("pkg", "Plain")
	clear := failureTestRow("pkg", "Assertion") + failureTestRow("pkg", "Panic")
	events := failureTestAttempt("pkg", "Plain", "fail", "file.go:9: expected 1\ncleanup.go:10: closing fixture\n")
	events = append(events, failureTestAttempt("pkg", "Assertion", "fail",
		"Error: expected 1, got 4\n"+strings.Repeat("cleanup.go:10: closing fixture\n", 30))...)
	events = append(events, failureTestAttempt("pkg", "Panic", "fail",
		"panic: fatal test error\n"+strings.Repeat("cleanup.go:10: closing fixture\n", 30))...)
	events = append(events, failureTestTimeout("fail")...)
	req := failureTestRequest(t, ambiguous+clear+failureTestRow("timeout/pkg", "-"), events)
	res, err := req.Run(context.Background())
	require.NoError(t, err)
	require.Equal(t, 3, res.Reported)
	require.Equal(t, 1, res.Omitted)
	require.Contains(t, res.Report, "1 more failing tests or packages")
	manifest := readFailureManifest(t, req.Manifest)
	targets, err := locateFailureDetails(context.Background(), strings.NewReader(failureTestLog(res.Report)), manifest.Entries)
	require.NoError(t, err)
	summary, err := os.ReadFile(req.Summary)
	require.NoError(t, err)
	updated, err := replaceFailureLinks(string(summary), failureTestURL, targets, 27)
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(updated, ambiguous))
	require.Equal(t, 3, strings.Count(updated, "#step:27:"))
}

// TestRenderFailureDetails_FinalAttempts keeps only the current attempt and
// respects the existing selected rows rather than adding failures that passed.
func TestRenderFailureDetails_FinalAttempts(t *testing.T) {
	t.Parallel()
	events := failureTestAttempt("pkg", "Parent/child", "fail", "old.go:1: old failure")
	events = append(events, failureTestAttempt("pkg", "Parent/child", "fail", "new.go:2: current failure")...)
	events = append(events, failureTestAttempt("pkg", "Retry", "fail", "retry.go:3: transient")...)
	events = append(events, failureTestAttempt("pkg", "Retry", "pass", "retry.go:3: passed")...)
	events = append(events, failureTestAttempt("a", "bc", "fail", "a.go:1: distinct failure")...)
	events = append(events, failureTestAttempt("ab", "c", "pass", "ab.go:1: passed")...)
	// Retry is deliberately included to verify the final-verdict safety check too.
	summary := failureTestRow("pkg", "Parent/child") + failureTestRow("pkg", "Retry") +
		failureTestRow("a", "bc") + failureTestRow("pkg", "-")
	req := failureTestRequest(t, summary, events)
	res, err := req.Run(context.Background())
	require.NoError(t, err)
	require.Equal(t, 2, res.Reported)
	require.Equal(t, 1, res.Omitted)
	require.Contains(t, res.Report, "current failure")
	require.Contains(t, res.Report, "a.bc")
	require.NotContains(t, res.Report, "old failure")
	require.NotContains(t, res.Report, "transient")
	require.NotContains(t, res.Report, "ab.c")
}

// TestRenderFailureDetails_NoFailures requires no event file on passing runs and
// removes stale metadata, so a prior attempt cannot leave obsolete links.
func TestRenderFailureDetails_NoFailures(t *testing.T) {
	t.Parallel()
	req := failureTestRequest(t, "", nil)
	require.NoError(t, os.Remove(req.Events))
	require.NoError(t, os.WriteFile(req.Manifest, []byte("stale"), 0o600))
	res, err := req.Run(context.Background())
	require.NoError(t, err)
	require.Zero(t, res.Reported)
	require.Contains(t, res.Report, "unchanged")
	require.NoFileExists(t, req.Manifest)
}

func failureTestTimeout(verdict string) []*failureTestEvent {
	return []*failureTestEvent{
		{Package: "timeout/pkg", Action: "start"},
		{Package: "timeout/pkg", Test: "TestMigration/raft", Action: "run"},
		{Package: "timeout/pkg", Test: "TestMigration/inmem", Action: "run"},
		{
			Package: "timeout/pkg", Test: "TestMigration/inmem", Action: "output",
			Output: "--- PASS: TestMigration/inmem (0.01s)\npanic: test timed out after 50m0s\n" +
				"\trunning tests:\n\t\tTestMigration/raft (50m0s)\ngoroutine 1 [chan receive]:\n",
		},
		{Package: "timeout/pkg", Test: "TestMigration/inmem", Action: "pass"},
		{Package: "timeout/pkg", Action: verdict},
	}
}

// TestRenderFailureDetails_PackageTimeout preserves the observed event shape:
// timeout output can belong to a passing subtest while only its package fails.
func TestRenderFailureDetails_PackageTimeout(t *testing.T) {
	t.Parallel()
	events := failureTestAttempt("vault", "TestIdentity", "fail", "identity_test.go:267: intentional failure")
	events = append(events, failureTestTimeout("fail")...)
	named := failureTestRow("vault", "TestIdentity")
	req := failureTestRequest(t, named+failureTestRow("timeout/pkg", "-"), events)
	for range 2 {
		res, err := req.Run(context.Background())
		require.NoError(t, err)
		require.Equal(t, 2, res.Reported)
		require.Contains(t, res.Report, "intentional failure")
		require.Contains(t, res.Report, "timeout/pkg.Package timeout")
		require.Contains(t, res.Report, "panic: test timed out after 50m0s")
		require.Contains(t, res.Report, "TestMigration/raft (50m0s)")
		require.NotContains(t, res.Report, "--- PASS:")
		summary, err := os.ReadFile(req.Summary)
		require.NoError(t, err)
		require.Equal(t, named+failureTestRow("timeout/pkg", failurePackageTimeout), string(summary))
		require.Len(t, readFailureManifest(t, req.Manifest).Entries, 2)
	}
}

// TestRenderFailureDetails_PackageFallback only labels final package timeouts,
// never build failures, incomplete attempts, or a timeout cleared on retry.
func TestRenderFailureDetails_PackageFallback(t *testing.T) {
	t.Parallel()
	for name, events := range map[string][]*failureTestEvent{
		"passed retry": append(failureTestTimeout("fail"), failureTestTimeout("pass")...),
		"fresh attempt": append(failureTestTimeout("fail"),
			&failureTestEvent{Package: "timeout/pkg", Action: "start"},
			&failureTestEvent{Package: "timeout/pkg", Action: "fail"}),
		"no timeout": {
			{Package: "timeout/pkg", Action: "output", Output: "build failed\n"},
			{Package: "timeout/pkg", Action: "fail"},
		},
		"no final verdict": failureTestTimeout("fail")[:5],
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			original := failureTestRow("timeout/pkg", "-")
			req := failureTestRequest(t, original, events)
			res, err := req.Run(context.Background())
			require.NoError(t, err)
			require.Zero(t, res.Reported)
			require.NoFileExists(t, req.Manifest)
			summary, err := os.ReadFile(req.Summary)
			require.NoError(t, err)
			require.Equal(t, original, string(summary))
		})
	}
}

// TestRenderFailureDetails_Bounds retains panic headlines and caps diagnostics
// without putting untrusted output into summary rows or manifest metadata.
func TestRenderFailureDetails_Bounds(t *testing.T) {
	t.Parallel()
	text := "setup.go:1: prior log\npanic: " + strings.Repeat("\u00e9", 1000) +
		"\n::error::untrusted | `text`\n" + strings.Repeat("stack frame\n", 500)
	summary := failureTestRow("timeout/pkg", "-")
	events := failureTestTimeout("fail")
	for i := range 12 {
		name := fmt.Sprintf("Test%02d", i)
		summary += failureTestRow("pkg", name)
		events = append(events, failureTestAttempt("pkg", name, "fail", text)...)
	}
	req := failureTestRequest(t, summary, events)
	res, err := req.Run(context.Background())
	require.NoError(t, err)
	require.Equal(t, 10, res.Reported)
	require.Equal(t, 3, res.Omitted)
	require.Contains(t, res.Report, "panic:")
	require.Contains(t, res.Report, "  ::error::untrusted | `text`")
	require.NotContains(t, res.Report, "prior log")
	require.NotContains(t, res.Report, "Package timeout")
	require.Contains(t, res.Report, "3 more failing tests or packages")
	require.Equal(t, failureMaxTests*(failureMaxLines-2), strings.Count(res.Report, "stack frame"))
	require.Less(t, len(res.Report), 70000)
	for _, line := range strings.Split(res.Report, "\n") {
		require.True(t, utf8.ValidString(line))
		if strings.HasPrefix(line, "  ") {
			require.LessOrEqual(t, len(line[2:]), failureMaxLineBytes)
		}
	}
	data, err := os.ReadFile(req.Manifest)
	require.NoError(t, err)
	require.NotContains(t, string(data), "untrusted")
	require.NotContains(t, string(data), "panic:")
	actual, err := os.ReadFile(req.Summary)
	require.NoError(t, err)
	require.Equal(t, summary, string(actual))
	require.Equal(t, "a b c", safeFailureLine("\x1b[31ma\tb\u202ec\x1b[0m"))
}

// TestRenderFailureDetails_BadInput returns explicit errors instead of fabricating
// diagnostics, and harmless build events do not hide selected test failures.
func TestRenderFailureDetails_BadInput(t *testing.T) {
	t.Parallel()
	for name, content := range map[string]string{
		"malformed": "{invalid}\n", "array": "[]\n", "null": "null\n",
		"oversized":      strings.Repeat("x", failureMaxEvent+1),
		"invalid output": `{"Package":"pkg","Test":"TestA","Action":"output","Output":42}`,
		"missing output": `{"Package":"pkg","Test":"TestA","Action":"output"}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			req := failureTestRequest(t, failureTestRow("pkg", "TestA"), nil)
			require.NoError(t, os.WriteFile(req.Events, []byte(content), 0o600))
			_, err := req.Run(context.Background())
			require.Error(t, err)
			require.NoFileExists(t, req.Manifest)
		})
	}
	req := failureTestRequest(t, failureTestRow("pkg", "TestA"),
		append([]*failureTestEvent{{Action: "build-fail"}}, failureTestAttempt("pkg", "TestA", "fail", "file.go:1: error")...))
	res, err := req.Run(context.Background())
	require.NoError(t, err)
	require.Equal(t, 1, res.Reported)
	require.NoError(t, os.Remove(req.Events))
	_, err = req.Run(context.Background())
	require.ErrorContains(t, err, "opening test events")
	require.NoFileExists(t, req.Manifest)
	for _, summary := range []string{"not a row\n", failureTestRow("pkg", "TestA") + failureTestRow("pkg", "TestA")} {
		_, err := selectFailureRows(summary)
		require.Error(t, err)
	}
}
