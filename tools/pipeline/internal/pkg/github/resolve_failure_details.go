// Copyright IBM Corp. 2026
// SPDX-License-Identifier: BUSL-1.1

package github

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	gh "github.com/google/go-github/v83/github"
	"github.com/jedib0t/go-pretty/v6/table"
)

var (
	failureMarkerPattern = regexp.MustCompile(`^vault-failure-entry:[0-9a-f]{32}$`)
	failureHashPattern   = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// ResolveFailureDetailsReq resolves only completed jobs in the current run attempt.
type ResolveFailureDetailsReq struct {
	Owner     string
	Repo      string
	ServerURL string
	RunID     string
	Attempt   string
	Manifests string
	Summaries string
	// LogClient downloads signed URLs without GitHub API credentials.
	LogClient *http.Client
}

// ResolveFailureDetailsRes records each artifact's outcome, including retained links.
type ResolveFailureDetailsRes struct {
	Artifacts []*FailureDetailsArtifact `json:"artifacts"`
}

// FailureDetailsArtifact describes a resolved, skipped, or rejected manifest.
type FailureDetailsArtifact struct {
	Name    string `json:"name"`
	Links   int    `json:"links"`
	Skipped bool   `json:"skipped"`
	Error   string `json:"error,omitempty"`
}

// Run processes artifacts independently; errors leave the affected summary untouched.
func (r *ResolveFailureDetailsReq) Run(ctx context.Context, client *gh.Client) (*ResolveFailureDetailsRes, error) {
	if r == nil || client == nil || r.Owner == "" || r.Repo == "" || r.ServerURL == "" ||
		r.RunID == "" || r.Attempt == "" || r.Manifests == "" || r.Summaries == "" {
		return nil, errors.New("GitHub client, repository, server URL, run, attempt and artifact directories are required")
	}
	slog.DebugContext(ctx, "listing failure manifests", "path", r.Manifests)
	paths, err := filepath.Glob(filepath.Join(r.Manifests, "failure-details-*.json"))
	if err != nil {
		return nil, fmt.Errorf("listing failure manifests: %w", err)
	}
	res := &ResolveFailureDetailsRes{Artifacts: []*FailureDetailsArtifact{}}
	var failures error
	for _, path := range paths {
		result := &FailureDetailsArtifact{Name: filepath.Base(path)}
		links, skipped, err := r.resolve(ctx, client, path)
		result.Links, result.Skipped = links, skipped
		if err != nil {
			result.Error = safeFailureLine(err.Error()) + "; original links retained"
			failures = errors.Join(failures, fmt.Errorf("%s: %w", result.Name, err))
			slog.WarnContext(ctx, "failure links unresolved; original links retained",
				"manifest", result.Name, "error", err)
		}
		res.Artifacts = append(res.Artifacts, result)
	}
	return res, failures
}

func (r *ResolveFailureDetailsReq) resolve(ctx context.Context, client *gh.Client, path string) (int, bool, error) {
	slog.DebugContext(ctx, "reading failure manifest", "path", path)
	info, err := os.Lstat(path)
	if err != nil {
		return 0, false, err
	}
	if !info.Mode().IsRegular() || info.Size() > 1024*1024 {
		return 0, false, errors.New("unsafe or oversized manifest")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, false, err
	}
	var manifest failureManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return 0, false, fmt.Errorf("decoding manifest: %w", err)
	}
	if manifest.Version != 2 {
		return 0, false, errors.New("unsupported manifest")
	}
	if manifest.Run == r.RunID && manifest.Attempt != r.Attempt {
		return 0, true, nil
	}
	prefix := r.ServerURL + "/" + r.Owner + "/" + r.Repo + "/actions/runs/" + r.RunID + "/job/"
	id := strings.TrimPrefix(manifest.JobURL, prefix)
	jobID, err := strconv.ParseInt(id, 10, 64)
	if err != nil || jobID <= 0 || strconv.FormatInt(jobID, 10) != id ||
		manifest.Run != r.RunID || !strings.HasPrefix(manifest.JobURL, prefix) {
		return 0, false, errors.New("manifest belongs to another repository or run")
	}
	if filepath.Base(manifest.Summary) != manifest.Summary ||
		!strings.HasPrefix(manifest.Summary, "failure-summary-") || !strings.HasSuffix(manifest.Summary, ".md") {
		return 0, false, errors.New("invalid summary filename")
	}
	if len(manifest.Entries) == 0 || len(manifest.Entries) > failureMaxTests {
		return 0, false, errors.New("invalid diagnostic count")
	}
	for _, entry := range manifest.Entries {
		if entry == nil || entry.Row == "" ||
			!failureMarkerPattern.MatchString(entry.Marker) || !failureHashPattern.MatchString(entry.SHA256) {
			return 0, false, errors.New("invalid diagnostic entry")
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	job, err := retryFailureRequest(ctx, func() (*gh.WorkflowJob, *gh.Response, error) {
		slog.DebugContext(ctx, "getting failure details job", "job_id", jobID)
		return client.Actions.GetWorkflowJobByID(ctx, r.Owner, r.Repo, jobID)
	})
	if err != nil {
		return 0, false, fmt.Errorf("getting job: %w", err)
	}
	if job.GetStatus() != "completed" || strconv.FormatInt(job.GetRunID(), 10) != r.RunID ||
		strconv.FormatInt(job.GetRunAttempt(), 10) != r.Attempt || job.GetHTMLURL() != manifest.JobURL {
		return 0, false, errors.New("source job is not completed in the current attempt")
	}
	stepNumber := int64(0)
	for _, step := range job.Steps {
		if step.GetName() == "Failure details" {
			if stepNumber != 0 || step.GetNumber() <= 0 {
				return 0, false, errors.New("cannot uniquely identify Failure details step")
			}
			stepNumber = step.GetNumber()
		}
	}
	if stepNumber == 0 {
		return 0, false, errors.New("cannot identify Failure details step")
	}
	log, err := r.jobLog(ctx, client, jobID)
	if err != nil {
		return 0, false, err
	}
	defer log.Close()
	targets, err := locateFailureDetails(ctx, log, manifest.Entries)
	if err != nil {
		return 0, false, err
	}
	summary := filepath.Join(r.Summaries, manifest.Summary)
	slog.DebugContext(ctx, "reading summary to resolve failure links", "path", summary)
	info, err = os.Lstat(summary)
	if err != nil {
		return 0, false, err
	}
	if !info.Mode().IsRegular() {
		return 0, false, errors.New("summary must be a regular file, not a symlink")
	}
	content, err := os.ReadFile(summary)
	if err != nil {
		return 0, false, err
	}
	updated, err := replaceFailureLinks(string(content), manifest.JobURL, targets, stepNumber)
	if err != nil {
		return 0, false, err
	}
	if err := writeFailureFile(ctx, summary, []byte(updated)); err != nil {
		return 0, false, err
	}
	return len(targets), false, nil
}

func (r *ResolveFailureDetailsReq) jobLog(ctx context.Context, client *gh.Client, id int64) (io.ReadCloser, error) {
	location, err := retryFailureRequest(ctx, func() (*url.URL, *gh.Response, error) {
		slog.DebugContext(ctx, "getting job log URL", "job_id", id)
		return client.Actions.GetWorkflowJobLogs(ctx, r.Owner, r.Repo, id, 3)
	})
	if err != nil {
		return nil, fmt.Errorf("getting job log URL: %w", err)
	}
	if location == nil || location.Scheme != "https" || location.Host == "" || location.User != nil {
		return nil, errors.New("invalid job log download URL")
	}
	slog.DebugContext(ctx, "downloading failure details job log", "job_id", id)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, location.String(), nil)
	if err != nil {
		return nil, err
	}
	// Signed log downloads must not receive the GitHub client's Authorization header.
	logClient := r.LogClient
	if logClient == nil {
		logClient = http.DefaultClient
	}
	response, err := logClient.Do(request)
	if err != nil {
		return nil, fmt.Errorf("downloading job log: %w", err)
	}
	if response.StatusCode != http.StatusOK || response.ContentLength > failureMaxLog {
		response.Body.Close()
		return nil, fmt.Errorf("job log unavailable or oversized (HTTP %d)", response.StatusCode)
	}
	return response.Body, nil
}

func retryFailureRequest[T any](ctx context.Context, request func() (T, *gh.Response, error)) (T, error) {
	for attempt := 0; ; attempt++ {
		value, response, err := request()
		if err == nil || attempt == 2 || response == nil || response.Response == nil ||
			response.StatusCode != http.StatusNotFound {
			return value, err
		}
		// Completed jobs and their logs can take a moment to become available.
		select {
		case <-ctx.Done():
			return value, ctx.Err()
		case <-time.After(time.Second << attempt):
		}
	}
}

func locateFailureDetails(ctx context.Context, log io.Reader, entries []*failureEntry) (map[string]int, error) {
	wanted := map[string]*failureEntry{}
	for _, entry := range entries {
		if _, exists := wanted[entry.Marker]; exists {
			return nil, errors.New("duplicate diagnostic markers")
		}
		wanted[entry.Marker] = entry
	}
	targets := map[string]int{}
	start, index, complete := -1, 0, false
	var pending *failureEntry
	limited := &io.LimitedReader{R: log, N: failureMaxLog + 1}
	scanner := bufio.NewScanner(limited)
	scanner.Buffer(make([]byte, 4096), failureMaxEvent)
	// LogScanner.Scan deliberately removes group records. Exact GitHub anchors
	// instead require raw LF positions, including hidden ##[endgroup] records.
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		line := failureTimestamp.ReplaceAllString(failureANSI.ReplaceAllString(scanner.Text(), ""), "")
		if line == failureStepHeader {
			if start >= 0 {
				return nil, errors.New("ambiguous Failure details step")
			}
			start = index
		}
		if pending != nil {
			if fmt.Sprintf("%x", sha256.Sum256([]byte(line))) != pending.SHA256 {
				return nil, errors.New("diagnostic changed or masked; refusing an uncertain link")
			}
			targets[pending.Row] = index - start + 1
			pending = nil
		}
		if entry, ok := wanted[line]; ok {
			if start < 0 || complete || targets[entry.Row] != 0 {
				return nil, errors.New("duplicate or misplaced diagnostic")
			}
			pending = entry
		}
		if start >= 0 && line == failureComplete {
			if complete {
				return nil, errors.New("duplicate report completion")
			}
			complete = true
		}
		index++
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("reading job log: %w", err)
	}
	if limited.N == 0 {
		return nil, errors.New("job log exceeds size limit")
	}
	if pending != nil || !complete || len(targets) != len(entries) {
		return nil, errors.New("incomplete Failure details log")
	}
	return targets, nil
}

func replaceFailureLinks(text, url string, targets map[string]int, step int64) (string, error) {
	rows := strings.SplitAfter(text, "\n")
	for row, position := range targets {
		fields := strings.Split(row, "|")
		index, count := -1, 0
		for i, candidate := range rows {
			if candidate == row {
				index, count = i, count+1
			}
		}
		if count != 1 || len(fields) != 8 || !strings.Contains(fields[6], "("+url+")") {
			return "", errors.New("diagnostic does not uniquely match its summary row")
		}
		fields[6] = strings.Replace(fields[6], "("+url+")", fmt.Sprintf("(%s#step:%d:%d)", url, step, position), 1)
		rows[index] = strings.Join(fields, "|")
	}
	return strings.Join(rows, ""), nil
}

// ToJSON encodes all outcomes, including partial failures.
func (r *ResolveFailureDetailsRes) ToJSON() ([]byte, error) { return json.Marshal(r) }

// ToTable renders a bounded status table without test output.
func (r *ResolveFailureDetailsRes) ToTable() string {
	if len(r.Artifacts) == 0 {
		return "No diagnostic artifacts; keeping existing job links."
	}
	t := table.NewWriter()
	t.AppendHeader(table.Row{"Manifest", "Links resolved", "Skipped", "Error"})
	for _, artifact := range r.Artifacts {
		t.AppendRow(table.Row{safeFailureLine(artifact.Name), artifact.Links, artifact.Skipped, artifact.Error})
	}
	return t.Render()
}
