// Copyright IBM Corp. 2016, 2025
// SPDX-License-Identifier: BUSL-1.1

package http

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/vault/sdk/framework"
	"github.com/hashicorp/vault/sdk/helper/consts"
	"github.com/hashicorp/vault/sdk/logical"
	"github.com/hashicorp/vault/vault"
	"github.com/hashicorp/vault/vault/cluster"
	"golang.org/x/net/http2"
)

// gateBackend is a test backend whose writes announce that they reached the
// active node and then wait until the test lets them finish.
type gateBackend struct {
	*framework.Backend

	started chan struct{}
	release chan struct{}
	writes  atomic.Int32
}

func (b *gateBackend) handleWrite(ctx context.Context, req *logical.Request, data *framework.FieldData) (*logical.Response, error) {
	b.writes.Add(1)
	select {
	case b.started <- struct{}{}:
	default:
	}
	select {
	case <-b.release:
	case <-time.After(30 * time.Second):
	}
	return &logical.Response{}, nil
}

type forwardingTestCluster struct {
	cluster *vault.TestCluster
	active  *vault.TestClusterCore
	standby *vault.TestClusterCore
	gate    *gateBackend
	client  *http.Client
}

func newForwardingTestCluster(t *testing.T) *forwardingTestCluster {
	t.Helper()
	gate := &gateBackend{
		started: make(chan struct{}, 16),
		release: make(chan struct{}),
	}
	gate.Backend = &framework.Backend{
		BackendType: logical.TypeLogical,
		Paths: []*framework.Path{
			{
				Pattern: "write",
				Operations: map[logical.Operation]framework.OperationHandler{
					logical.UpdateOperation: &framework.PathOperation{Callback: gate.handleWrite},
				},
			},
		},
	}
	cluster := vault.NewTestCluster(t, &vault.CoreConfig{
		LogicalBackends: map[string]logical.Factory{
			"gate": func(ctx context.Context, conf *logical.BackendConfig) (logical.Backend, error) {
				return gate, nil
			},
		},
	}, &vault.TestClusterOptions{
		HandlerFunc:        Handler,
		InmemClusterLayers: true,
	})

	tc := &forwardingTestCluster{cluster: cluster, gate: gate}
	for _, c := range cluster.Cores {
		standby, err := c.Core.Standby()
		if err != nil {
			t.Fatal(err)
		}
		if standby {
			if tc.standby == nil {
				tc.standby = c
			}
		} else {
			tc.active = c
		}
	}
	if tc.active == nil || tc.standby == nil {
		t.Fatal("expected an active node and a standby node")
	}

	transport := &http.Transport{TLSClientConfig: tc.active.TLSConfig()}
	if err := http2.ConfigureTransport(transport); err != nil {
		t.Fatal(err)
	}
	tc.client = &http.Client{
		Transport: transport,
		Timeout:   60 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	if code, body := tc.do(t, "PUT", tc.active, "sys/mounts/gate", `{"type":"gate"}`); code != http.StatusNoContent {
		t.Fatalf("mounting gate backend: %d %s", code, body)
	}
	return tc
}

func (tc *forwardingTestCluster) do(t *testing.T, method string, core *vault.TestClusterCore, path, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, fmt.Sprintf("https://%s/v1/%s", core.APIAddress(), path), bytes.NewBufferString(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(consts.AuthHeaderName, tc.cluster.RootToken)
	resp, err := tc.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func (tc *forwardingTestCluster) inmem(t *testing.T, core *vault.TestClusterCore) *cluster.InmemLayer {
	t.Helper()
	layer, ok := core.NetworkLayer().(*cluster.InmemLayer)
	if !ok {
		t.Fatalf("expected in-memory cluster layer, got %T", core.NetworkLayer())
	}
	return layer
}

// TestHTTP_Forwarding_FailedAfterSendDoesNotRedirect covers
// https://github.com/hashicorp/vault/issues/32262: when a standby has sent a
// request to the active node but the forwarding connection breaks before the
// response comes back, the standby must not answer with a 307 redirect, because
// a client that follows it would send the request again and a non-idempotent
// write could run twice.
func TestHTTP_Forwarding_FailedAfterSendDoesNotRedirect(t *testing.T) {
	tc := newForwardingTestCluster(t)

	// Sanity check: forwarding works while the connection is healthy.
	close(tc.gate.release)
	if code, body := tc.do(t, "PUT", tc.standby, "gate/write", `{}`); code != http.StatusOK {
		t.Fatalf("forwarded write on healthy connection: %d %s", code, body)
	}
	tc.gate.release = make(chan struct{})
	before := tc.gate.writes.Load()
	// Drop the signal left by the sanity-check write.
	select {
	case <-tc.gate.started:
	default:
	}

	type result struct {
		code int
		body string
	}
	done := make(chan result, 1)
	go func() {
		code, body := tc.do(t, "PUT", tc.standby, "gate/write", `{}`)
		done <- result{code, body}
	}()

	// Wait until the active node is handling the forwarded write, then cut the
	// cluster connections so the response cannot get back to the standby.
	select {
	case <-tc.gate.started:
	case <-time.After(30 * time.Second):
		t.Fatal("forwarded write did not reach the active node")
	}
	tc.inmem(t, tc.active).Partition()
	tc.inmem(t, tc.standby).Partition()
	close(tc.gate.release)

	var res result
	select {
	case res = <-done:
	case <-time.After(60 * time.Second):
		t.Fatal("standby did not answer the forwarded write")
	}

	if res.code == 307 {
		t.Fatalf("standby redirected a request that the active node had already received: %d %s", res.code, res.body)
	}
	if res.code != http.StatusConflict {
		t.Fatalf("expected 409 for a forwarded request with unknown outcome, got %d %s", res.code, res.body)
	}
	var errResp struct {
		Errors []string `json:"errors"`
	}
	if err := json.Unmarshal([]byte(res.body), &errResp); err != nil {
		t.Fatalf("decoding error response %q: %v", res.body, err)
	}
	if len(errResp.Errors) == 0 {
		t.Fatalf("expected an error message, got %q", res.body)
	}
	if got := tc.gate.writes.Load() - before; got != 1 {
		t.Fatalf("expected the write to run once on the active node, ran %d times", got)
	}
}

// TestHTTP_Forwarding_FailedBeforeSendRedirects checks that a standby still
// falls back to a 307 redirect when the request could not be sent to the active
// node at all, since in that case the active node cannot have processed it.
func TestHTTP_Forwarding_FailedBeforeSendRedirects(t *testing.T) {
	tc := newForwardingTestCluster(t)

	close(tc.gate.release)
	if code, body := tc.do(t, "PUT", tc.standby, "gate/write", `{}`); code != http.StatusOK {
		t.Fatalf("forwarded write on healthy connection: %d %s", code, body)
	}

	tc.inmem(t, tc.active).Partition()
	tc.inmem(t, tc.standby).Partition()

	code, body := tc.do(t, "PUT", tc.standby, "gate/write", `{}`)
	if code != 307 {
		t.Fatalf("expected 307 redirect when the request was not sent to the active node, got %d %s", code, body)
	}
}
