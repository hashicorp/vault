// Copyright IBM Corp. 2016, 2025
// SPDX-License-Identifier: MPL-2.0

package api

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
)

// redirectedBody is what the server behind the redirect saw.
type redirectedBody struct {
	requests      int
	body          []byte
	contentLength int64
}

// newRedirectTestClient returns a client for a server that answers every
// request with the given redirect status, like a standby node does, and a
// record of what arrived at the redirect target.
func newRedirectTestClient(t *testing.T, status int) (*Client, *redirectedBody) {
	t.Helper()

	got := &redirectedBody{}
	active := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, err := io.ReadAll(req.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		got.requests++
		got.body = body
		got.contentLength = req.ContentLength
		w.Write([]byte(`{"data":{"snapshot_id":"test"}}`))
	}))
	t.Cleanup(active.Close)

	standby := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		io.Copy(io.Discard, req.Body)
		w.Header().Set("Location", active.URL+req.URL.RequestURI())
		w.WriteHeader(status)
	}))
	t.Cleanup(standby.Close)

	config := DefaultConfig()
	config.Address = standby.URL
	config.MaxRetries = 0
	client, err := NewClient(config)
	if err != nil {
		t.Fatal(err)
	}
	client.SetToken("test")
	return client, got
}

func TestClientRedirectResendsBody(t *testing.T) {
	// Larger than the buffers in net/http and io.Copy.
	payload := bytes.Repeat([]byte("snapshot"), 64*1024)

	file := filepath.Join(t.TempDir(), "snapshot")
	if err := os.WriteFile(file, payload, 0o600); err != nil {
		t.Fatal(err)
	}

	bodies := map[string]func(t *testing.T) io.Reader{
		"only io.Reader": func(t *testing.T) io.Reader {
			return io.MultiReader(bytes.NewReader(payload))
		},
		"io.ReadCloser": func(t *testing.T) io.Reader {
			return io.NopCloser(io.MultiReader(bytes.NewReader(payload)))
		},
		"bytes.Reader": func(t *testing.T) io.Reader { return bytes.NewReader(payload) },
		"bytes.Buffer": func(t *testing.T) io.Reader { return bytes.NewBuffer(payload) },
		"os.File": func(t *testing.T) io.Reader {
			f, err := os.Open(file)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { f.Close() })
			return f
		},
	}

	calls := map[string]func(c *Client, body io.Reader) error{
		"RaftLoadLocalSnapshot": func(c *Client, body io.Reader) error {
			_, err := c.Sys().RaftLoadLocalSnapshot(body)
			return err
		},
		"RawRequest": func(c *Client, body io.Reader) error {
			r := c.NewRequest(http.MethodPost, "/v1/test")
			r.Body = body
			resp, err := c.RawRequest(r)
			if resp != nil {
				resp.Body.Close()
			}
			return err
		},
	}

	for callName, call := range calls {
		for bodyName, body := range bodies {
			t.Run(callName+"/"+bodyName, func(t *testing.T) {
				for _, status := range []int{
					http.StatusMovedPermanently,
					http.StatusFound,
					http.StatusTemporaryRedirect,
				} {
					client, got := newRedirectTestClient(t, status)
					if err := call(client, body(t)); err != nil {
						t.Errorf("%d: %s", status, err)
						continue
					}
					if got.requests != 1 {
						t.Errorf("%d: expected 1 redirected request, got %d", status, got.requests)
					}
					if !bytes.Equal(got.body, payload) {
						t.Errorf("%d: expected %d bytes after the redirect, got %d", status, len(payload), len(got.body))
					}
				}
			})
		}
	}
}

func TestClientRedirectEmptyAndFailingBody(t *testing.T) {
	client, got := newRedirectTestClient(t, http.StatusTemporaryRedirect)
	if _, err := client.Sys().RaftLoadLocalSnapshot(io.MultiReader()); err != nil {
		t.Fatal(err)
	}
	if got.requests != 1 || got.contentLength != 0 {
		t.Fatalf("expected 1 request with Content-Length 0, got %d with %d", got.requests, got.contentLength)
	}

	errRead := errors.New("read failed")
	client, got = newRedirectTestClient(t, http.StatusTemporaryRedirect)
	if _, err := client.Sys().RaftLoadLocalSnapshot(iotest.ErrReader(errRead)); !errors.Is(err, errRead) {
		t.Fatalf("expected %q, got %v", errRead, err)
	}
	if got.requests != 0 {
		t.Fatalf("expected no request, got %d", got.requests)
	}
}

// A caller may refill its reader and send the same Request again.
func TestClientRedirectKeepsCallerBody(t *testing.T) {
	client, got := newRedirectTestClient(t, http.StatusTemporaryRedirect)
	r := client.NewRequest(http.MethodPost, "/v1/test")
	body := bufio.NewReader(strings.NewReader("first"))
	r.Body = body

	for _, want := range []string{"first", "second"} {
		resp, err := client.RawRequest(r)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if string(got.body) != want {
			t.Fatalf("expected %q, got %q", want, got.body)
		}
		body.Reset(strings.NewReader("second"))
	}
}
