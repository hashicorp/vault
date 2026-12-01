// Copyright IBM Corp. 2026
// SPDX-License-Identifier: BUSL-1.1

package github

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	gh "github.com/google/go-github/v83/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func failureTestLog(report string) string {
	rows := []string{"previous step", failureStepHeader, "source", "", "##[endgroup]"}
	rows = append(rows, strings.Split(strings.TrimSuffix(report, "\n"), "\n")...)
	return "2026-11-05T18:00:00Z " + strings.Join(rows, "\n2026-11-05T18:00:00Z ") + "\n"
}

// TestLocateFailureDetails_RawPositions counts blank and hidden group records,
// rejects uncertain targets, and keeps untouched fallback rows byte-for-byte.
func TestLocateFailureDetails_RawPositions(t *testing.T) {
	t.Parallel()
	row := failureTestRow("pkg", "TestA")
	req := failureTestRequest(t, row, failureTestAttempt("pkg", "TestA", "fail", "file.go:9: expected 1, got 4"))
	res, err := req.Run(context.Background())
	require.NoError(t, err)
	entries := readFailureManifest(t, req.Manifest).Entries
	log := failureTestLog(res.Report)
	targets, err := locateFailureDetails(context.Background(), strings.NewReader(log), entries)
	require.NoError(t, err)
	require.Equal(t, map[string]int{row: 7}, targets)
	untouched := failureTestRow("pkg", "TestOmitted")
	updated, err := replaceFailureLinks(row+untouched, failureTestURL, targets, 24)
	require.NoError(t, err)
	require.Equal(t, strings.Replace(row, failureTestURL, failureTestURL+"#step:24:7", 1)+untouched, updated)
	for name, broken := range map[string]string{
		"masked":             strings.ReplaceAll(log, "expected 1", "***"),
		"missing complete":   strings.ReplaceAll(log, failureComplete, ""),
		"duplicate marker":   strings.ReplaceAll(log, entries[0].Marker, entries[0].Marker+"\n"+entries[0].Marker),
		"duplicate step":     log + failureStepHeader + "\n",
		"marker before step": entries[0].Marker + "\n" + log,
		"duplicate complete": log + failureComplete + "\n",
		"truncated line":     strings.Split(log, "  file.go:")[0],
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := locateFailureDetails(context.Background(), strings.NewReader(broken), entries)
			require.Error(t, err)
		})
	}
	_, err = locateFailureDetails(context.Background(), strings.NewReader(log), append(entries, entries[0]))
	require.ErrorContains(t, err, "duplicate diagnostic markers")
	_, err = replaceFailureLinks(row+row, failureTestURL, targets, 24)
	require.Error(t, err)
	_, err = replaceFailureLinks(row, "https://other.example/job/456", targets, 24)
	require.Error(t, err)
}

// TestResolveFailureDetails_HTTP exercises the real GitHub client, signed log
// download and exact link replacement without contacting GitHub or leaking auth.
func TestResolveFailureDetails_HTTP(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		apiStatus int
		logStatus int
		job       string
		masked    bool
		wantErr   string
		retry     bool
		jobRetry  bool
		partial   bool
		symlink   bool
	}{
		"resolved":        {},
		"API forbidden":   {apiStatus: 403, wantErr: "getting job"},
		"log unavailable": {logStatus: 500, wantErr: "job log unavailable"},
		"masked":          {masked: true, wantErr: "changed or masked"},
		"wrong attempt":   {job: `{"status":"completed","run_id":123,"run_attempt":2}`, wantErr: "current attempt"},
		"running job":     {job: `{"status":"in_progress"}`, wantErr: "current attempt"},
		"no step": {
			job:     `{"status":"completed","run_id":123,"run_attempt":1,"html_url":"` + failureTestURL + `"}`,
			wantErr: "cannot identify",
		},
		"duplicate step": {
			job: `{"status":"completed","run_id":123,"run_attempt":1,"html_url":"` + failureTestURL +
				`","steps":[{"name":"Failure details","number":24},{"name":"Failure details","number":25}]}`,
			wantErr: "uniquely identify",
		},
		"newly available logs": {retry: true},
		"newly available job":  {jobRetry: true},
		"partial resolution":   {partial: true, wantErr: "unsupported manifest"},
		"summary symlink":      {symlink: true, wantErr: "summary must be a regular file"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			row := failureTestRow("pkg", "TestA")
			render := failureTestRequest(t, row, failureTestAttempt("pkg", "TestA", "fail", "file.go:1: expected 1, got 4"))
			report, err := render.Run(context.Background())
			require.NoError(t, err)
			if tc.partial {
				require.NoError(t, os.WriteFile(filepath.Join(filepath.Dir(render.Manifest), "failure-details-broken.json"), []byte("{}"), 0o600))
			}
			if tc.symlink {
				require.NoError(t, os.Rename(render.Summary, render.Summary+".target"))
				require.NoError(t, os.Symlink(render.Summary+".target", render.Summary))
			}
			log := failureTestLog(report.Report)
			if tc.masked {
				log = strings.ReplaceAll(log, "expected 1", "***")
			}
			job := tc.job
			if job == "" {
				job = `{"status":"completed","run_id":123,"run_attempt":1,"html_url":"` + failureTestURL +
					`","steps":[{"name":"Failure details","number":24}]}`
			}
			var serverURL string
			logRequests := 0
			jobRequests := 0
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodGet, r.Method)
				switch r.URL.Path {
				case "/repos/hashicorp/vault-enterprise/actions/jobs/456":
					assert.NotEmpty(t, r.Header.Get("Authorization"))
					jobRequests++
					if tc.jobRetry && jobRequests == 1 {
						http.Error(w, "not ready", http.StatusNotFound)
						return
					}
					if tc.apiStatus != 0 {
						w.WriteHeader(tc.apiStatus)
						return
					}
					fmt.Fprint(w, job)
				case "/repos/hashicorp/vault-enterprise/actions/jobs/456/logs":
					logRequests++
					if tc.retry && logRequests == 1 {
						http.Error(w, "not ready", http.StatusNotFound)
						return
					}
					w.Header().Set("Location", serverURL+"/download")
					w.WriteHeader(http.StatusFound)
				case "/download":
					assert.Empty(t, r.Header.Get("Authorization"), "signed log download must not receive API auth")
					if tc.logStatus != 0 {
						w.WriteHeader(tc.logStatus)
						return
					}
					fmt.Fprint(w, log)
				default:
					t.Errorf("unexpected request %s", r.URL)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			t.Cleanup(server.Close)
			serverURL = server.URL
			client := gh.NewClient(server.Client()).WithAuthToken("test-api-token")
			client.BaseURL, err = url.Parse(server.URL + "/")
			require.NoError(t, err)
			req := &ResolveFailureDetailsReq{
				Owner: "hashicorp", Repo: "vault-enterprise", ServerURL: "https://github.com",
				RunID: "123", Attempt: "1", Manifests: filepath.Dir(render.Manifest),
				Summaries: filepath.Dir(render.Summary), LogClient: server.Client(),
			}
			res, err := req.Run(context.Background(), client)
			content, readErr := os.ReadFile(render.Summary)
			require.NoError(t, readErr)
			if tc.partial {
				require.ErrorContains(t, err, tc.wantErr)
				require.Len(t, res.Artifacts, 2)
				require.Contains(t, res.Artifacts[0].Error, "original links retained")
				require.Equal(t, 1, res.Artifacts[1].Links)
				require.Contains(t, string(content), "#step:24:7")
			} else if tc.wantErr != "" {
				require.Len(t, res.Artifacts, 1)
				require.ErrorContains(t, err, tc.wantErr)
				require.Equal(t, row, string(content))
				require.Contains(t, res.Artifacts[0].Error, "original links retained")
			} else {
				require.Len(t, res.Artifacts, 1)
				require.NoError(t, err)
				require.Equal(t, 1, res.Artifacts[0].Links)
				require.Contains(t, string(content), "#step:24:7")
			}
			data, err := res.ToJSON()
			require.NoError(t, err)
			require.True(t, json.Valid(data))
			require.Contains(t, res.ToTable(), "LINKS RESOLVED")
		})
	}
}

// TestResolveFailureDetails_InvalidArtifacts rejects traversal, symlinks, stale
// metadata and malformed entries before any network call or summary rewrite.
func TestResolveFailureDetails_InvalidArtifacts(t *testing.T) {
	t.Parallel()
	for name, mutate := range map[string]func(*testing.T, *RenderFailureDetailsReq, *failureManifest){
		"path traversal": func(t *testing.T, r *RenderFailureDetailsReq, m *failureManifest) {
			m.Summary = "../failure-summary-other.md"
		},
		"wrong run": func(t *testing.T, r *RenderFailureDetailsReq, m *failureManifest) { m.Run = "999" },
		"wrong repository": func(t *testing.T, r *RenderFailureDetailsReq, m *failureManifest) {
			m.JobURL = "https://other.example/job/456"
		},
		"empty entries":  func(t *testing.T, r *RenderFailureDetailsReq, m *failureManifest) { m.Entries = nil },
		"null entry":     func(t *testing.T, r *RenderFailureDetailsReq, m *failureManifest) { m.Entries[0] = nil },
		"invalid marker": func(t *testing.T, r *RenderFailureDetailsReq, m *failureManifest) { m.Entries[0].Marker = "bogus" },
		"invalid hash":   func(t *testing.T, r *RenderFailureDetailsReq, m *failureManifest) { m.Entries[0].SHA256 = "bogus" },
		"old attempt":    func(t *testing.T, r *RenderFailureDetailsReq, m *failureManifest) { m.Attempt = "0" },
		"manifest symlink": func(t *testing.T, r *RenderFailureDetailsReq, m *failureManifest) {
			require.NoError(t, os.Rename(r.Manifest, r.Manifest+".target"))
			require.NoError(t, os.Symlink(r.Manifest+".target", r.Manifest))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			row := failureTestRow("pkg", "TestA")
			render := failureTestRequest(t, row, failureTestAttempt("pkg", "TestA", "fail", "file.go:1: failure"))
			_, err := render.Run(context.Background())
			require.NoError(t, err)
			manifest := readFailureManifest(t, render.Manifest)
			mutate(t, render, manifest)
			data, err := json.Marshal(manifest)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(render.Manifest, data, 0o600))
			client := gh.NewClient(&http.Client{Transport: failureRejectTransport{t: t}})
			req := &ResolveFailureDetailsReq{
				Owner: "hashicorp", Repo: "vault-enterprise", ServerURL: "https://github.com",
				RunID: "123", Attempt: "1", Manifests: filepath.Dir(render.Manifest), Summaries: filepath.Dir(render.Summary),
			}
			res, err := req.Run(context.Background(), client)
			if name == "old attempt" {
				require.NoError(t, err)
				require.True(t, res.Artifacts[0].Skipped)
			} else {
				require.Error(t, err)
			}
			content, err := os.ReadFile(render.Summary)
			require.NoError(t, err)
			require.Equal(t, row, string(content))
		})
	}
}

type failureRejectTransport struct{ t *testing.T }

func (r failureRejectTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r.t.Errorf("unexpected network request %s", req.URL)
	return nil, fmt.Errorf("unexpected network request")
}

// TestLocateFailureDetails_Limits bounds total log bytes and honors cancellation.
func TestLocateFailureDetails_Limits(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := locateFailureDetails(ctx, strings.NewReader("a\n"), nil)
	require.ErrorIs(t, err, context.Canceled)
	// Generate large logs without allocating a log-sized buffer.
	_, err = locateFailureDetails(context.Background(), io.LimitReader(failureRepeatedLog{}, failureMaxLog+2), nil)
	require.ErrorContains(t, err, "size limit")
}

type failureRepeatedLog struct{}

func (failureRepeatedLog) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'x'
		if i%4096 == 4095 {
			p[i] = '\n'
		}
	}
	return len(p), nil
}
