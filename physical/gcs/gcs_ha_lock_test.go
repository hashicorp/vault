// Copyright IBM Corp. 2016, 2025
// SPDX-License-Identifier: BUSL-1.1

package gcs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"cloud.google.com/go/storage"
	log "github.com/hashicorp/go-hclog"
	"github.com/hashicorp/vault/sdk/helper/logging"
	"github.com/hashicorp/vault/sdk/physical"
	"github.com/stretchr/testify/require"
	"google.golang.org/api/option"
)

const testLockKey = "core/lock"

// TestHABackend_fakeGCS runs the generic HA backend tests against an in-memory
// GCS fake, so the lock is exercised without GCP credentials.
func TestHABackend_fakeGCS(t *testing.T) {
	fake := newFakeGCS(t)
	b := newTestHABackend(t, fake, nil)
	b2 := newTestHABackend(t, fake, nil)

	physical.ExerciseHABackend(t, b, b2)
}

// TestLock_holderStepsDownBeforeLockCanBeTaken verifies that a lock holder
// whose GCS requests stop completing gives the lock up before another node can
// acquire it. Otherwise two nodes act as the active node at the same time.
func TestLock_holderStepsDownBeforeLockCanBeTaken(t *testing.T) {
	fake := newFakeGCS(t)
	transportA := newHangingTransport(t)
	nodeA := newTestHABackend(t, fake, transportA)
	nodeB := newTestHABackend(t, fake, nil)

	lockA := newTestLock(t, nodeA, "a")
	lostA, err := lockA.Lock(nil)
	require.NoError(t, err)
	require.NotNil(t, lostA)

	// GCS stops answering node A: its renewals and watches never complete.
	transportA.hang()

	lockB := newTestLock(t, nodeB, "b")
	t.Cleanup(func() { lockB.Unlock() })
	lostB, err := lockB.Lock(nil)
	require.NoError(t, err)
	require.NotNil(t, lostB)

	select {
	case <-lostA:
	default:
		t.Fatal("node B acquired the lock while node A still holds it")
	}
}

// TestLock_renewalDoesNotTakeOverAnotherHoldersLock verifies that renewing the
// lock never overwrites a lock record written by another identity, even one
// that is older than the TTL, and that the holder treats it as a lost lock.
func TestLock_renewalDoesNotTakeOverAnotherHoldersLock(t *testing.T) {
	fake := newFakeGCS(t)
	node := newTestHABackend(t, fake, nil)

	lock := newTestLock(t, node, "a")
	// Only the renewal loop may look at the lock record in this test.
	lock.watchRetryInterval = time.Hour
	lost, err := lock.Lock(nil)
	require.NoError(t, err)
	require.NotNil(t, lost)

	// Another node took the lock and has since stopped renewing it.
	fake.putLockRecord(t, testLockKey, &LockRecord{
		Key:       testLockKey,
		Value:     "b",
		Identity:  "other-identity",
		Timestamp: time.Now().UTC().Add(-time.Hour),
	})

	select {
	case <-lost:
	case <-time.After(10 * lock.renewInterval):
		t.Fatal("holder did not give up a lock that another identity holds")
	}
	require.Equal(t, "other-identity", fake.lockRecord(t, testLockKey).Identity,
		"renewal overwrote another identity's lock")
}

// newTestLock returns a lock with short durations. Its TTL leaves room for a
// few renewals.
func newTestLock(t *testing.T, b *Backend, value string) *Lock {
	t.Helper()

	pl, err := b.LockWith(testLockKey, value)
	require.NoError(t, err)

	l := pl.(*Lock)
	l.renewInterval = 100 * time.Millisecond
	l.retryInterval = 50 * time.Millisecond
	l.ttl = 600 * time.Millisecond
	l.watchRetryInterval = 100 * time.Millisecond
	return l
}

// newTestHABackend returns an HA-enabled backend whose lock client talks to
// fake. A nil transport uses the default one.
func newTestHABackend(t *testing.T, fake *fakeGCS, transport http.RoundTripper) *Backend {
	t.Helper()

	if transport == nil {
		transport = http.DefaultTransport
	}
	client, err := storage.NewClient(context.Background(),
		option.WithEndpoint(fake.server.URL+"/storage/v1/"),
		option.WithHTTPClient(&http.Client{Transport: transport}),
	)
	require.NoError(t, err)
	t.Cleanup(func() { client.Close() })

	return &Backend{
		bucket:    "test-bucket",
		haEnabled: true,
		haClient:  client,
		logger:    logging.NewVaultLogger(log.Trace).Named(t.Name()),
	}
}

// hangingTransport passes requests through until hang is called. From then on,
// requests block until their context ends or the test finishes, as if GCS had
// stopped responding.
type hangingTransport struct {
	hangCh    chan struct{}
	releaseCh chan struct{}
	hangOnce  sync.Once
}

func newHangingTransport(t *testing.T) *hangingTransport {
	ht := &hangingTransport{
		hangCh:    make(chan struct{}),
		releaseCh: make(chan struct{}),
	}
	t.Cleanup(func() { close(ht.releaseCh) })
	return ht
}

func (ht *hangingTransport) hang() {
	ht.hangOnce.Do(func() { close(ht.hangCh) })
}

func (ht *hangingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	select {
	case <-ht.hangCh:
	default:
		return http.DefaultTransport.RoundTrip(req)
	}

	select {
	case <-req.Context().Done():
		return nil, req.Context().Err()
	case <-ht.releaseCh:
		return nil, errors.New("hanging transport released")
	}
}

// fakeGCS implements the parts of the GCS JSON API that the HA lock uses:
// reading object metadata, multipart uploads and deletes, all with generation
// preconditions.
type fakeGCS struct {
	server *httptest.Server

	mu         sync.Mutex
	generation int64
	objects    map[string]*fakeObject
}

type fakeObject struct {
	generation     int64
	metageneration int64
	metadata       map[string]string
}

func newFakeGCS(t *testing.T) *fakeGCS {
	f := &fakeGCS{objects: map[string]*fakeObject{}}
	f.server = httptest.NewServer(http.HandlerFunc(f.serveHTTP))
	t.Cleanup(f.server.Close)
	return f
}

// putLockRecord writes a lock record directly, as another node would.
func (f *fakeGCS) putLockRecord(t *testing.T, key string, r *LockRecord) {
	t.Helper()

	data, err := json.Marshal(r)
	require.NoError(t, err)

	f.mu.Lock()
	defer f.mu.Unlock()
	f.generation++
	f.objects[key] = &fakeObject{
		generation:     f.generation,
		metageneration: 1,
		metadata:       map[string]string{"lock": string(data)},
	}
}

// lockRecord returns the stored lock record.
func (f *fakeGCS) lockRecord(t *testing.T, key string) *LockRecord {
	t.Helper()

	f.mu.Lock()
	defer f.mu.Unlock()
	obj, ok := f.objects[key]
	require.True(t, ok, "lock object %q does not exist", key)

	var r LockRecord
	require.NoError(t, json.Unmarshal([]byte(obj.metadata["lock"]), &r))
	return &r
}

func (f *fakeGCS) serveHTTP(w http.ResponseWriter, req *http.Request) {
	path := req.URL.EscapedPath()
	switch {
	case req.Method == http.MethodPost && strings.HasPrefix(path, "/upload/storage/v1/b/"):
		f.insert(w, req)
	case strings.HasPrefix(path, "/storage/v1/b/") && strings.Contains(path, "/o/"):
		name, err := url.PathUnescape(path[strings.Index(path, "/o/")+len("/o/"):])
		if err != nil {
			writeGCSError(w, http.StatusBadRequest, err.Error())
			return
		}
		switch req.Method {
		case http.MethodGet:
			f.get(w, name)
		case http.MethodDelete:
			f.delete(w, req, name)
		default:
			writeGCSError(w, http.StatusNotImplemented, req.Method+" "+path)
		}
	default:
		writeGCSError(w, http.StatusNotImplemented, req.Method+" "+path)
	}
}

func (f *fakeGCS) get(w http.ResponseWriter, name string) {
	f.mu.Lock()
	defer f.mu.Unlock()

	obj, ok := f.objects[name]
	if !ok {
		writeGCSError(w, http.StatusNotFound, "No such object: "+name)
		return
	}
	writeGCSObject(w, name, obj)
}

func (f *fakeGCS) insert(w http.ResponseWriter, req *http.Request) {
	if uploadType := req.URL.Query().Get("uploadType"); uploadType != "multipart" {
		writeGCSError(w, http.StatusNotImplemented, "uploadType "+uploadType)
		return
	}
	_, params, err := mime.ParseMediaType(req.Header.Get("Content-Type"))
	if err != nil {
		writeGCSError(w, http.StatusBadRequest, err.Error())
		return
	}
	part, err := multipart.NewReader(req.Body, params["boundary"]).NextPart()
	if err != nil {
		writeGCSError(w, http.StatusBadRequest, err.Error())
		return
	}
	var attrs struct {
		Name     string            `json:"name"`
		Metadata map[string]string `json:"metadata"`
	}
	if err := json.NewDecoder(part).Decode(&attrs); err != nil {
		writeGCSError(w, http.StatusBadRequest, err.Error())
		return
	}
	// Drain the media part.
	io.Copy(io.Discard, req.Body)

	f.mu.Lock()
	defer f.mu.Unlock()

	existing := f.objects[attrs.Name]
	if !preconditionsMet(req, existing) {
		writeGCSError(w, http.StatusPreconditionFailed, "Precondition Failed")
		return
	}
	f.generation++
	obj := &fakeObject{
		generation:     f.generation,
		metageneration: 1,
		metadata:       attrs.Metadata,
	}
	f.objects[attrs.Name] = obj
	writeGCSObject(w, attrs.Name, obj)
}

func (f *fakeGCS) delete(w http.ResponseWriter, req *http.Request, name string) {
	f.mu.Lock()
	defer f.mu.Unlock()

	existing, ok := f.objects[name]
	if !ok {
		writeGCSError(w, http.StatusNotFound, "No such object: "+name)
		return
	}
	if !preconditionsMet(req, existing) {
		writeGCSError(w, http.StatusPreconditionFailed, "Precondition Failed")
		return
	}
	delete(f.objects, name)
	w.WriteHeader(http.StatusNoContent)
}

// preconditionsMet checks the ifGenerationMatch and ifMetagenerationMatch
// query parameters. ifGenerationMatch=0 means the object must not exist.
func preconditionsMet(req *http.Request, obj *fakeObject) bool {
	q := req.URL.Query()
	if v := q.Get("ifGenerationMatch"); v != "" {
		gen, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return false
		}
		if gen == 0 {
			return obj == nil
		}
		if obj == nil || obj.generation != gen {
			return false
		}
	}
	if v := q.Get("ifMetagenerationMatch"); v != "" {
		metagen, err := strconv.ParseInt(v, 10, 64)
		if err != nil || obj == nil || obj.metageneration != metagen {
			return false
		}
	}
	return true
}

func writeGCSObject(w http.ResponseWriter, name string, obj *fakeObject) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"kind":           "storage#object",
		"bucket":         "test-bucket",
		"name":           name,
		"generation":     strconv.FormatInt(obj.generation, 10),
		"metageneration": strconv.FormatInt(obj.metageneration, 10),
		"metadata":       obj.metadata,
	})
}

func writeGCSError(w http.ResponseWriter, code int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]any{
			"code":    code,
			"message": fmt.Sprintf("fake GCS: %s", message),
		},
	})
}
