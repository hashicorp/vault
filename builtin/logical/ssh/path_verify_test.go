// Copyright IBM Corp. 2016, 2026
// SPDX-License-Identifier: BUSL-1.1

package ssh

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/vault/api"
	"github.com/hashicorp/vault/helper/testhelpers/corehelpers"
	vaulthttp "github.com/hashicorp/vault/http"
	"github.com/hashicorp/vault/sdk/helper/locksutil"
	"github.com/hashicorp/vault/sdk/logical"
	"github.com/hashicorp/vault/vault"
	"github.com/stretchr/testify/require"
)

const (
	verifyTestRole        = "otp-role"
	verifyTestConcurrency = 20
)

// gatedStorage holds Get calls that return an OTP entry until `waiters`
// callers have read it, or until the timeout passes. Without per-OTP
// serialization, every caller reads the entry before any caller deletes it.
// With serialization, only one caller reaches Get at a time, so the timeout
// lets it proceed.
type gatedStorage struct {
	logical.Storage
	waiters int32
	arrived atomic.Int32
	release chan struct{}
	once    sync.Once
	timeout time.Duration
}

func (g *gatedStorage) Get(ctx context.Context, key string) (*logical.StorageEntry, error) {
	entry, err := g.Storage.Get(ctx, key)
	if err != nil || entry == nil || !strings.HasPrefix(key, "otp/") {
		return entry, err
	}
	if g.arrived.Add(1) >= g.waiters {
		g.once.Do(func() { close(g.release) })
	}
	select {
	case <-g.release:
	case <-time.After(g.timeout):
	}
	return entry, err
}

// failingDeleteStorage fails deletes of OTP entries while fail is set.
type failingDeleteStorage struct {
	logical.Storage
	fail atomic.Bool
}

func (f *failingDeleteStorage) Delete(ctx context.Context, key string) error {
	if f.fail.Load() && strings.HasPrefix(key, "otp/") {
		return errors.New("injected delete failure")
	}
	return f.Storage.Delete(ctx, key)
}

type verifyResult struct {
	resp *logical.Response
	err  error
}

// newOTPTestBackend returns a backend with an OTP role and its storage.
func newOTPTestBackend(t *testing.T) (logical.Backend, logical.Storage) {
	t.Helper()
	storage := &logical.InmemStorage{}
	b, err := Factory(ctx, &logical.BackendConfig{
		Logger:      corehelpers.NewTestLogger(t),
		StorageView: storage,
		System:      &logical.StaticSystemView{},
	})
	require.NoError(t, err)

	resp, err := b.HandleRequest(ctx, &logical.Request{
		Operation: logical.UpdateOperation,
		Path:      "roles/" + verifyTestRole,
		Storage:   storage,
		Data: map[string]interface{}{
			"key_type":     testOTPKeyType,
			"default_user": testUserName,
			"cidr_list":    testCIDRList,
		},
	})
	require.NoError(t, err)
	require.False(t, resp != nil && resp.IsError(), "%#v", resp)
	return b, storage
}

func createVerifyTestOTP(t *testing.T, b logical.Backend, s logical.Storage) string {
	t.Helper()
	resp, err := b.HandleRequest(ctx, &logical.Request{
		Operation: logical.UpdateOperation,
		Path:      "creds/" + verifyTestRole,
		Storage:   s,
		Data: map[string]interface{}{
			"username": testUserName,
			"ip":       testIP,
		},
	})
	require.NoError(t, err)
	require.NotNil(t, resp)
	require.False(t, resp.IsError(), "%#v", resp)
	return resp.Data["key"].(string)
}

func verifyTestOTP(b logical.Backend, s logical.Storage, otp string) verifyResult {
	resp, err := b.HandleRequest(ctx, &logical.Request{
		Operation: logical.UpdateOperation,
		Path:      "verify",
		Storage:   s,
		Data:      map[string]interface{}{"otp": otp},
	})
	return verifyResult{resp: resp, err: err}
}

func verifyTestOTPConcurrently(b logical.Backend, s logical.Storage, otp string, n int) []verifyResult {
	results := make([]verifyResult, n)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			results[i] = verifyTestOTP(b, s, otp)
		}(i)
	}
	close(start)
	wg.Wait()
	return results
}

func requireSingleVerifyWinner(t *testing.T, results []verifyResult) {
	t.Helper()
	winners := 0
	for _, r := range results {
		require.NoError(t, r.err)
		require.NotNil(t, r.resp)
		if r.resp.IsError() {
			require.Contains(t, r.resp.Error().Error(), "OTP not found")
			continue
		}
		winners++
		// The result stays bound to the original username, IP and role.
		require.Equal(t, testUserName, r.resp.Data["username"])
		require.Equal(t, testIP, r.resp.Data["ip"])
		require.Equal(t, verifyTestRole, r.resp.Data["role_name"])
	}
	require.Equal(t, 1, winners, "expected exactly one successful verification")
}

// TestSSHBackend_OTPVerify_ConsumedOnce_Gated verifies that an OTP is consumed
// exactly once even when two verify requests are forced to read the OTP entry
// before either one deletes it. The gated storage makes the overlap
// deterministic, so this fails reliably if reading and deleting the OTP are
// not a single serialized step.
func TestSSHBackend_OTPVerify_ConsumedOnce_Gated(t *testing.T) {
	t.Parallel()
	b, s := newOTPTestBackend(t)
	otp := createVerifyTestOTP(t, b, s)

	gated := &gatedStorage{
		Storage: s,
		waiters: 2,
		release: make(chan struct{}),
		timeout: 300 * time.Millisecond,
	}
	requireSingleVerifyWinner(t, verifyTestOTPConcurrently(b, gated, otp, 2))
}

// TestSSHBackend_OTPVerify_ConsumedOnce_Concurrent verifies that many
// simultaneous verify requests for the same OTP yield exactly one success, and
// that the successful response keeps the original username, IP and role.
func TestSSHBackend_OTPVerify_ConsumedOnce_Concurrent(t *testing.T) {
	t.Parallel()
	b, s := newOTPTestBackend(t)
	for i := 0; i < 20; i++ {
		otp := createVerifyTestOTP(t, b, s)
		requireSingleVerifyWinner(t, verifyTestOTPConcurrently(b, s, otp, verifyTestConcurrency))
	}
}

// TestSSHBackend_OTPVerify_Sequential verifies that sequential verification of
// an OTP succeeds the first time and fails with "OTP not found" afterwards.
func TestSSHBackend_OTPVerify_Sequential(t *testing.T) {
	t.Parallel()
	b, s := newOTPTestBackend(t)
	otp := createVerifyTestOTP(t, b, s)

	first := verifyTestOTP(b, s, otp)
	require.NoError(t, first.err)
	require.False(t, first.resp.IsError())
	require.Equal(t, testUserName, first.resp.Data["username"])
	require.Equal(t, testIP, first.resp.Data["ip"])
	require.Equal(t, verifyTestRole, first.resp.Data["role_name"])

	second := verifyTestOTP(b, s, otp)
	require.NoError(t, second.err)
	require.True(t, second.resp.IsError())
	require.Contains(t, second.resp.Error().Error(), "OTP not found")
}

// TestSSHBackend_OTPVerify_StorageDeleteFailsClosed verifies that when the
// storage delete fails, verify returns an error and no username, IP or role,
// does not deadlock on repeated failures, and leaves the OTP usable exactly
// once after storage recovers.
func TestSSHBackend_OTPVerify_StorageDeleteFailsClosed(t *testing.T) {
	t.Parallel()
	b, s := newOTPTestBackend(t)
	otp := createVerifyTestOTP(t, b, s)

	fs := &failingDeleteStorage{Storage: s}
	fs.fail.Store(true)

	// Fail twice in a row so that a lock leaked by the first failure would
	// block the second attempt.
	for i := 0; i < 2; i++ {
		done := make(chan verifyResult, 1)
		go func() { done <- verifyTestOTP(b, fs, otp) }()
		select {
		case r := <-done:
			require.Error(t, r.err)
			require.Nil(t, r.resp)
		case <-time.After(5 * time.Second):
			t.Fatal("verify did not return after storage failure (possible deadlock)")
		}
	}

	fs.fail.Store(false)
	requireSingleVerifyWinner(t, []verifyResult{verifyTestOTP(b, fs, otp), verifyTestOTP(b, fs, otp)})
}

// TestSSHBackend_OTPVerify_ConsumedOnce_HTTP verifies, through a real test
// cluster and the unauthenticated HTTP verify endpoint, that simultaneous
// requests for the same OTP yield exactly one success.
func TestSSHBackend_OTPVerify_ConsumedOnce_HTTP(t *testing.T) {
	t.Parallel()
	coreConfig := &vault.CoreConfig{
		LogicalBackends: map[string]logical.Factory{
			"ssh": Factory,
		},
	}
	cluster := vault.NewTestCluster(t, coreConfig, &vault.TestClusterOptions{
		HandlerFunc: vaulthttp.Handler,
	})
	client := cluster.Cores[0].Client

	require.NoError(t, client.Sys().Mount("ssh", &api.MountInput{Type: "ssh"}))
	_, err := client.Logical().Write("ssh/roles/"+verifyTestRole, map[string]interface{}{
		"key_type":     testOTPKeyType,
		"default_user": testUserName,
		"cidr_list":    testCIDRList,
	})
	require.NoError(t, err)

	secret, err := client.Logical().Write("ssh/creds/"+verifyTestRole, map[string]interface{}{
		"username": testUserName,
		"ip":       testIP,
	})
	require.NoError(t, err)
	require.NotNil(t, secret)
	otp := secret.Data["key"].(string)

	// The verify endpoint is unauthenticated.
	unauth, err := client.Clone()
	require.NoError(t, err)
	unauth.SetToken("")

	type result struct {
		secret *api.Secret
		err    error
	}
	results := make([]result, verifyTestConcurrency)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			s, err := unauth.Logical().Write("ssh/verify", map[string]interface{}{"otp": otp})
			results[i] = result{secret: s, err: err}
		}(i)
	}
	close(start)
	wg.Wait()

	winners := 0
	for _, r := range results {
		if r.err != nil {
			require.Contains(t, r.err.Error(), "OTP not found")
			continue
		}
		winners++
		require.NotNil(t, r.secret)
		require.Equal(t, testUserName, r.secret.Data["username"])
		require.Equal(t, testIP, r.secret.Data["ip"])
		require.Equal(t, verifyTestRole, r.secret.Data["role_name"])
	}
	require.Equal(t, 1, winners)
}

// requireBlockedUntilUnlocked runs fn while the caller holds lock, and checks
// that fn does not finish until the lock is released.
func requireBlockedUntilUnlocked(t *testing.T, lock interface{ Unlock() }, fn func()) {
	t.Helper()

	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()

	select {
	case <-done:
		t.Fatal("operation finished while the per-OTP lock was held")
	case <-time.After(200 * time.Millisecond):
	}

	lock.Unlock()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("operation did not finish after the per-OTP lock was released")
	}
}

// TestSSHBackend_OTPRevoke_SharesOTPLock verifies that revoking an OTP waits
// for the same per-OTP lock that verify uses, so the two cannot interleave.
func TestSSHBackend_OTPRevoke_SharesOTPLock(t *testing.T) {
	t.Parallel()
	b, s := newOTPTestBackend(t)
	otp := createVerifyTestOTP(t, b, s)

	be := b.(*backend)
	salt, err := be.Salt(ctx)
	require.NoError(t, err)
	lock := locksutil.LockForKey(be.otpLocks, salt.SaltID(otp))
	lock.Lock()

	requireBlockedUntilUnlocked(t, lock, func() {
		resp, err := b.HandleRequest(ctx, &logical.Request{
			Operation: logical.RevokeOperation,
			Storage:   s,
			Secret: &logical.Secret{
				InternalData: map[string]interface{}{
					"secret_type": SecretOTPType,
					"otp":         otp,
				},
			},
		})
		require.NoError(t, err)
		require.Nil(t, resp)
	})

	// The OTP is gone after the revoke.
	res := verifyTestOTP(b, s, otp)
	require.NoError(t, res.err)
	require.True(t, res.resp.IsError())
	require.Contains(t, res.resp.Error().Error(), "OTP not found")
}

// TestSSHBackend_OTPCreate_SharesOTPLock verifies that storing a new OTP waits
// for the same per-OTP lock that verify uses, and that an existing entry is
// never overwritten.
func TestSSHBackend_OTPCreate_SharesOTPLock(t *testing.T) {
	t.Parallel()
	b, s := newOTPTestBackend(t)
	be := b.(*backend)

	lock := locksutil.LockForKey(be.otpLocks, "salted-otp-id")
	lock.Lock()

	var stored bool
	requireBlockedUntilUnlocked(t, lock, func() {
		var err error
		stored, err = be.storeNewOTP(ctx, s, "salted-otp-id", &sshOTP{Username: testUserName, IP: testIP, RoleName: verifyTestRole})
		require.NoError(t, err)
	})
	require.True(t, stored)

	stored, err := be.storeNewOTP(ctx, s, "salted-otp-id", &sshOTP{Username: "other", IP: testIP, RoleName: verifyTestRole})
	require.NoError(t, err)
	require.False(t, stored, "an existing OTP entry must not be overwritten")

	entry, err := be.getOTP(ctx, s, "salted-otp-id")
	require.NoError(t, err)
	require.Equal(t, testUserName, entry.Username)
}
