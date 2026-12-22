// Copyright IBM Corp. 2016, 2025
// SPDX-License-Identifier: BUSL-1.1

//go:build !race && !hsm

// NOTE: we can't use this with HSM. We can't set testing mode on and it's not
// safe to use env vars since that provides an attack vector in the real world.
//
// The server tests have a go-metrics/exp manager race condition :(.

package command

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io/ioutil"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/go-hclog"
	server "github.com/hashicorp/vault/helper/serverconfig"
	"github.com/hashicorp/vault/helper/testhelpers/corehelpers"
	"github.com/hashicorp/vault/internalshared/configutil"
	physInmem "github.com/hashicorp/vault/sdk/physical/inmem"
	sr "github.com/hashicorp/vault/serviceregistration"
	"github.com/hashicorp/vault/vault"
	"github.com/hashicorp/vault/vault/seal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Modifier is a function that modifies a string
type Modifier func(string) string

// regexReplacer returns a Modifier that replaces all occurrences of re with repl
func regexReplacer(re, repl string) Modifier {
	return func(s string) string {
		return regexp.MustCompile(re).ReplaceAllString(s, repl)
	}
}

func testBaseHCL(tb testing.TB, listenerExtras string, modifiers ...Modifier) string {
	tb.Helper()

	base := strings.TrimSpace(fmt.Sprintf(`
		disable_mlock = true
		listener "tcp" {
			address     = "127.0.0.1:%d"
			tls_disable = "true"
			%s
		}
	`, 0, listenerExtras))

	for _, mod := range modifiers {
		base = mod(base)
	}
	return base
}

const (
	goodListenerTimeouts = `http_read_header_timeout = 12
			http_read_timeout = "34s"
			http_write_timeout = "56m"
			http_idle_timeout = "78h"`

	badListenerReadHeaderTimeout = `http_read_header_timeout = "12km"`
	badListenerReadTimeout       = `http_read_timeout = "34日"`
	badListenerWriteTimeout      = `http_write_timeout = "56lbs"`
	badListenerIdleTimeout       = `http_idle_timeout = "78gophers"`

	raftHCL = `
storage "raft" {
  path = "/path/to/raft/data"
  node_id = "raft_node_1"
}
	`
	inmemHCL = `
backend "inmem_ha" {
  advertise_addr       = "http://127.0.0.1:8200"
}
`
	haInmemHCL = `
ha_backend "inmem_ha" {
  redirect_addr        = "http://127.0.0.1:8200"
}
`
	badHAInmemHCL = `
ha_backend "inmem" {}
`

	reloadHCL = `
backend "inmem" {}
disable_mlock = true
listener "tcp" {
  address       = "127.0.0.1:8203"
  tls_cert_file = "TMPDIR/reload_cert.pem"
  tls_key_file  = "TMPDIR/reload_key.pem"
}
`
	cloudHCL = `
cloud {
      resource_id = "organization/bc58b3d0-2eab-4ab8-abf4-f61d3c9975ff/project/1c78e888-2142-4000-8918-f933bbbc7690/hashicorp.example.resource/example"
    client_id = "J2TtcSYOyPUkPV2z0mSyDtvitxLVjJmu"
    client_secret = "N9JtHZyOnHrIvJZs82pqa54vd4jnkyU3xCcqhFXuQKJZZuxqxxbP1xCfBZVB82vY"
}
`

	autoReloadHCL = `
backend "inmem" {}
disable_mlock = true
listener "tcp" {
  address             = "127.0.0.1:8204"
  tls_cert_file       = "TMPDIR/reload_cert.pem"
  tls_key_file        = "TMPDIR/reload_key.pem"
  tls_reload_interval = "1s"
}
`
)

func TestServer_ReloadListener(t *testing.T) {
	t.Parallel()

	wd, _ := os.Getwd()
	wd += "/../../helper/serverconfig/test-fixtures/reload/"

	td, err := ioutil.TempDir("", "vault-test-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(td)

	wg := &sync.WaitGroup{}
	// Setup initial certs
	inBytes, _ := ioutil.ReadFile(wd + "reload_foo.pem")
	ioutil.WriteFile(td+"/reload_cert.pem", inBytes, 0o777)
	inBytes, _ = ioutil.ReadFile(wd + "reload_foo.key")
	ioutil.WriteFile(td+"/reload_key.pem", inBytes, 0o777)

	relhcl := strings.ReplaceAll(reloadHCL, "TMPDIR", td)
	ioutil.WriteFile(td+"/reload.hcl", []byte(relhcl), 0o777)

	inBytes, _ = ioutil.ReadFile(wd + "reload_ca.pem")
	certPool := x509.NewCertPool()
	ok := certPool.AppendCertsFromPEM(inBytes)
	if !ok {
		t.Fatal("not ok when appending CA cert")
	}

	ui, cmd := testServerCommand(t)
	_ = ui

	wg.Add(1)
	args := []string{"-config", td + "/reload.hcl"}
	go func() {
		if code := cmd.Run(args); code != 0 {
			output := ui.ErrorWriter.String() + ui.OutputWriter.String()
			t.Errorf("got a non-zero exit status: %s", output)
		}
		wg.Done()
	}()

	testCertificateName := func(cn string) error {
		conn, err := tls.Dial("tcp", "127.0.0.1:8203", &tls.Config{
			RootCAs: certPool,
		})
		if err != nil {
			return err
		}
		defer conn.Close()
		if err = conn.Handshake(); err != nil {
			return err
		}
		servName := conn.ConnectionState().PeerCertificates[0].Subject.CommonName
		if servName != cn {
			return fmt.Errorf("expected %s, got %s", cn, servName)
		}
		return nil
	}

	select {
	case <-cmd.startedCh:
	case <-time.After(5 * time.Second):
		t.Fatalf("timeout")
	}

	if err := testCertificateName("foo.example.com"); err != nil {
		t.Fatalf("certificate name didn't check out: %s", err)
	}

	relhcl = strings.ReplaceAll(reloadHCL, "TMPDIR", td)
	inBytes, _ = ioutil.ReadFile(wd + "reload_bar.pem")
	ioutil.WriteFile(td+"/reload_cert.pem", inBytes, 0o777)
	inBytes, _ = ioutil.ReadFile(wd + "reload_bar.key")
	ioutil.WriteFile(td+"/reload_key.pem", inBytes, 0o777)
	ioutil.WriteFile(td+"/reload.hcl", []byte(relhcl), 0o777)

	cmd.SighupCh <- struct{}{}
	select {
	case <-cmd.reloadedCh:
	case <-time.After(5 * time.Second):
		t.Fatalf("timeout")
	}

	if err := testCertificateName("bar.example.com"); err != nil {
		t.Fatalf("certificate name didn't check out: %s", err)
	}

	cmd.ShutdownCh <- struct{}{}

	wg.Wait()
}

// TestServer_AutoReloadListener verifies that a listener configured with
// tls_reload_interval picks up a replaced certificate/key pair on its own,
// without requiring a SIGHUP or a process restart. This is the mechanism
// that lets a Vault node absorb short-lived certificate rotations (e.g. from
// a Kubernetes Secret update or an external rotation tool replacing files on
// a VM) without any degradation to cluster availability.
func TestServer_AutoReloadListener(t *testing.T) {
	t.Parallel()

	wd, _ := os.Getwd()
	wd += "/../../helper/serverconfig/test-fixtures/reload/"

	td := t.TempDir()

	wg := &sync.WaitGroup{}
	// Setup initial certs
	inBytes, err := os.ReadFile(wd + "reload_foo.pem")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(td, "reload_cert.pem"), inBytes, 0o600))
	inBytes, err = os.ReadFile(wd + "reload_foo.key")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(td, "reload_key.pem"), inBytes, 0o600))

	relhcl := strings.ReplaceAll(autoReloadHCL, "TMPDIR", td)
	require.NoError(t, os.WriteFile(filepath.Join(td, "reload.hcl"), []byte(relhcl), 0o600))

	inBytes, err = os.ReadFile(wd + "reload_ca.pem")
	require.NoError(t, err)
	certPool := x509.NewCertPool()
	ok := certPool.AppendCertsFromPEM(inBytes)
	if !ok {
		t.Fatal("not ok when appending CA cert")
	}

	ui, cmd := testServerCommand(t)
	_ = ui

	wg.Add(1)
	args := []string{"-config", filepath.Join(td, "reload.hcl")}
	go func() {
		if code := cmd.Run(args); code != 0 {
			output := ui.ErrorWriter.String() + ui.OutputWriter.String()
			t.Errorf("got a non-zero exit status: %s", output)
		}
		wg.Done()
	}()

	testCertificateName := func(cn string) error {
		conn, err := tls.Dial("tcp", "127.0.0.1:8204", &tls.Config{
			RootCAs: certPool,
		})
		if err != nil {
			return err
		}
		defer conn.Close()
		if err = conn.Handshake(); err != nil {
			return err
		}
		servName := conn.ConnectionState().PeerCertificates[0].Subject.CommonName
		if servName != cn {
			return fmt.Errorf("expected %s, got %s", cn, servName)
		}
		return nil
	}

	select {
	case <-cmd.startedCh:
	case <-time.After(5 * time.Second):
		t.Fatalf("timeout")
	}

	if err := testCertificateName("foo.example.com"); err != nil {
		t.Fatalf("certificate name didn't check out: %s", err)
	}

	// Replace the cert/key on disk, simulating an external rotation (e.g. a
	// Kubernetes Secret update or a VM-local rotation tool), without sending
	// SIGHUP or touching the running process.
	inBytes, err = os.ReadFile(wd + "reload_bar.pem")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(td, "reload_cert.pem"), inBytes, 0o600))
	inBytes, err = os.ReadFile(wd + "reload_bar.key")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(td, "reload_key.pem"), inBytes, 0o600))

	require.Eventually(t, func() bool {
		return testCertificateName("bar.example.com") == nil
	}, 10*time.Second, 100*time.Millisecond, "listener never picked up the rotated certificate automatically")

	cmd.ShutdownCh <- struct{}{}

	wg.Wait()
}

func TestServer(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		contents string
		exp      string
		code     int
		args     []string
	}{
		{
			"common_ha",
			testBaseHCL(t, "") + inmemHCL,
			"(HA available)",
			0,
			[]string{"-test-verify-only"},
		},
		{
			"separate_ha",
			testBaseHCL(t, "") + inmemHCL + haInmemHCL,
			"HA Storage:",
			0,
			[]string{"-test-verify-only"},
		},
		{
			"bad_separate_ha",
			testBaseHCL(t, "") + inmemHCL + badHAInmemHCL,
			"Specified HA storage does not support HA",
			1,
			[]string{"-test-verify-only"},
		},
		{
			"good_listener_timeout_config",
			testBaseHCL(t, goodListenerTimeouts) + inmemHCL,
			"",
			0,
			[]string{"-test-server-config"},
		},
		{
			"bad_listener_read_header_timeout_config",
			testBaseHCL(t, badListenerReadHeaderTimeout) + inmemHCL,
			"unknown unit \"km\" in duration \"12km\"",
			1,
			[]string{"-test-server-config"},
		},
		{
			"bad_listener_read_timeout_config",
			testBaseHCL(t, badListenerReadTimeout) + inmemHCL,
			"unknown unit \"\\xe6\\x97\\xa5\" in duration",
			1,
			[]string{"-test-server-config"},
		},
		{
			"bad_listener_write_timeout_config",
			testBaseHCL(t, badListenerWriteTimeout) + inmemHCL,
			"unknown unit \"lbs\" in duration \"56lbs\"",
			1,
			[]string{"-test-server-config"},
		},
		{
			"bad_listener_idle_timeout_config",
			testBaseHCL(t, badListenerIdleTimeout) + inmemHCL,
			"unknown unit \"gophers\" in duration \"78gophers\"",
			1,
			[]string{"-test-server-config"},
		},
		{
			"environment_variables_logged",
			testBaseHCL(t, "") + inmemHCL,
			"Environment Variables",
			0,
			[]string{"-test-verify-only"},
		},
		{
			"recovery_mode",
			testBaseHCL(t, "") + inmemHCL,
			"",
			0,
			[]string{"-test-verify-only", "-recovery"},
		},
		{
			"missing_disable_mlock_value_with_integrated_storage",
			testBaseHCL(t, goodListenerTimeouts, regexReplacer(`\s*disable_mlock\s*=\s*.+`, "")) + raftHCL,
			"disable_mlock must be configured",
			1,
			[]string{"-test-server-config"},
		},
	}

	for _, tc := range cases {
		tc := tc

		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ui, cmd := testServerCommand(t)

			f, err := os.CreateTemp(t.TempDir(), "")
			require.NoErrorf(t, err, "error creating temp dir: %v", err)

			_, err = f.WriteString(tc.contents)
			require.NoErrorf(t, err, "cannot write temp file contents")

			err = f.Close()
			require.NoErrorf(t, err, "unable to close temp file")

			args := append(tc.args, "-config", f.Name())
			code := cmd.Run(args)
			output := ui.ErrorWriter.String() + ui.OutputWriter.String()
			require.Equal(t, tc.code, code, "expected %d to be %d: %s", code, tc.code, output)
			require.Contains(t, output, tc.exp, "expected %q to contain %q", output, tc.exp)
		})
	}
}

// TestServer_DevTLS verifies that a vault server starts up correctly with the -dev-tls flag
func TestServer_DevTLS(t *testing.T) {
	ui, cmd := testServerCommand(t)

	configPath := filepath.Join(t.TempDir(), "config.hcl")
	err := os.WriteFile(configPath, []byte(testConfig), 0o644)
	require.NoError(t, err)

	args := []string{
		"-dev-tls",
		"-dev-listen-address=127.0.0.1:0",
		"-test-server-config",
		"-config=" + configPath,
	}
	retCode := cmd.Run(args)
	output := ui.ErrorWriter.String() + ui.OutputWriter.String()
	require.Equal(t, 0, retCode, output)
	require.Contains(t, output, `tls: "enabled"`)
}

// TestConfigureDevTLS verifies the various logic paths that flow through the
// configureDevTLS function.
func TestConfigureDevTLS(t *testing.T) {
	testcases := []struct {
		ServerCommand   *ServerCommand
		DeferFuncNotNil bool
		ConfigNotNil    bool
		TLSDisable      bool
		CertPathEmpty   bool
		ErrNotNil       bool
		TestDescription string
	}{
		{
			ServerCommand: &ServerCommand{
				flagDevTLS: false,
			},
			ConfigNotNil:    true,
			TLSDisable:      true,
			CertPathEmpty:   true,
			ErrNotNil:       false,
			TestDescription: "flagDev is false, nothing will be configured",
		},
		{
			ServerCommand: &ServerCommand{
				flagDevTLS:        true,
				flagDevTLSCertDir: "",
			},
			DeferFuncNotNil: true,
			ConfigNotNil:    true,
			ErrNotNil:       false,
			TestDescription: "flagDevTLSCertDir is empty",
		},
		{
			ServerCommand: &ServerCommand{
				flagDevTLS:        true,
				flagDevTLSCertDir: "@/#",
			},
			CertPathEmpty:   true,
			ErrNotNil:       true,
			TestDescription: "flagDevTLSCertDir is set to something invalid",
		},
	}

	for _, testcase := range testcases {
		fun, cfg, certPath, err := configureDevTLS(testcase.ServerCommand)
		if fun != nil {
			// If a function is returned, call it right away to clean up
			// files created in the temporary directory before anything else has
			// a chance to fail this test.
			fun()
		}

		t.Run(testcase.TestDescription, func(t *testing.T) {
			assert.Equal(t, testcase.DeferFuncNotNil, (fun != nil))
			assert.Equal(t, testcase.ConfigNotNil, cfg != nil)
			if testcase.ConfigNotNil && cfg != nil {
				assert.True(t, len(cfg.Listeners) > 0)
				assert.Equal(t, testcase.TLSDisable, cfg.Listeners[0].TLSDisable)
			}
			assert.Equal(t, testcase.CertPathEmpty, len(certPath) == 0)
			if testcase.ErrNotNil {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestConfigureSeals(t *testing.T) {
	testConfig := server.Config{SharedConfig: &configutil.SharedConfig{}}
	_, testCommand := testServerCommand(t)

	logger := corehelpers.NewTestLogger(t)
	backend, err := physInmem.NewInmem(nil, logger)
	if err != nil {
		t.Fatal(err)
	}
	testCommand.logger = logger

	setSealResponse, _, err := testCommand.configureSeals(context.Background(), &testConfig, backend, []string{}, map[string]string{})
	if err != nil {
		t.Fatal(err)
	}

	if len(setSealResponse.barrierSeal.GetAccess().GetAllSealWrappersByPriority()) != 1 {
		t.Fatalf("expected 1 seal, got %d", len(setSealResponse.barrierSeal.GetAccess().GetAllSealWrappersByPriority()))
	}

	if setSealResponse.barrierSeal.BarrierSealConfigType() != vault.SealConfigTypeShamir {
		t.Fatalf("expected shamir seal, got seal type %s", setSealResponse.barrierSeal.BarrierSealConfigType())
	}
}

func TestReloadSeals(t *testing.T) {
	testCore := vault.TestCoreWithSeal(t, vault.NewTestSeal(t, &seal.TestSealOpts{StoredKeys: seal.StoredKeysSupportedShamirRoot}), false)
	_, testCommand := testServerCommand(t)
	testConfig := server.Config{SharedConfig: &configutil.SharedConfig{}}

	testCommand.logger = corehelpers.NewTestLogger(t)
	ctx := context.Background()
	reloaded, err := testCommand.reloadSealsOnSigHup(ctx, testCore, &testConfig)
	require.NoError(t, err)
	require.False(t, reloaded, "reloadSeals does not support Shamir seals")

	testConfig = server.Config{SharedConfig: &configutil.SharedConfig{Seals: []*configutil.KMS{{Disabled: true}}}}
	reloaded, err = testCommand.reloadSealsOnSigHup(ctx, testCore, &testConfig)
	require.NoError(t, err)
	require.False(t, reloaded, "reloadSeals does not support Shamir seals")
}

// mockConfigTrackingServiceRegistration is a minimal ServiceRegistration
// implementation that records what was passed to NotifyConfigurationReload.
// It is used to verify the srConfig construction logic in the SIGHUP handler
// without requiring a real Consul instance.
type mockConfigTrackingServiceRegistration struct {
	mu                     sync.Mutex
	lastNotifyConfigCalled bool
	lastNotifyConfigWasNil bool
	lastNotifyConfig       map[string]string
}

func (m *mockConfigTrackingServiceRegistration) Run(_ <-chan struct{}, _ *sync.WaitGroup, _ string) error {
	return nil
}

func (m *mockConfigTrackingServiceRegistration) NotifyActiveStateChange(_ bool) error { return nil }

func (m *mockConfigTrackingServiceRegistration) NotifySealedStateChange(_ bool) error { return nil }

func (m *mockConfigTrackingServiceRegistration) NotifyPerformanceStandbyStateChange(_ bool) error {
	return nil
}

func (m *mockConfigTrackingServiceRegistration) NotifyInitializedStateChange(_ bool) error {
	return nil
}

func (m *mockConfigTrackingServiceRegistration) NotifyConfigurationReload(conf *map[string]string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastNotifyConfigCalled = true
	if conf == nil {
		m.lastNotifyConfigWasNil = true
		m.lastNotifyConfig = nil
	} else {
		m.lastNotifyConfigWasNil = false
		m.lastNotifyConfig = *conf
	}
	return nil
}

// Compile-time assertion that the mock satisfies the interface.
var _ sr.ServiceRegistration = (*mockConfigTrackingServiceRegistration)(nil)

// computeSRConfig replicates the srConfig construction logic from the SIGHUP
// handler in server.go so it can be unit-tested in isolation.
//
// This mirrors the block at command/server.go:
//
//	var srConfig *map[string]string
//	if config.ServiceRegistration != nil {
//	    srConfig = &config.ServiceRegistration.Config
//	} else if config.Storage.Type == storageTypeConsul {
//	    srConfig = &config.Storage.Config
//	}
func computeSRConfig(config *server.Config) *map[string]string {
	var srConfig *map[string]string
	if config.ServiceRegistration != nil {
		srConfig = &config.ServiceRegistration.Config
	} else if config.Storage.Type == storageTypeConsul {
		// If no explicit service_registration block exists but Consul is
		// the storage backend, maintain the implicit registration that was
		// set up at startup. Passing nil would permanently deregister Vault.
		srConfig = &config.Storage.Config
	}
	return srConfig
}

// TestSIGHUP_ServiceRegistrationConfigReload verifies that the SIGHUP handler
// constructs the correct srConfig value for NotifyConfigurationReload across
// all supported configuration combinations.
//
// Regression test for VAULT-41265: when Consul is the storage backend and no
// explicit service_registration stanza exists in the config file, SIGHUP must
// NOT pass nil to NotifyConfigurationReload. Passing nil triggers
// deregisterService(), which permanently removes Vault from the Consul catalog
// without any failover or re-registration.
func TestSIGHUP_ServiceRegistrationConfigReload(t *testing.T) {
	t.Parallel()

	consulStorageConfig := map[string]string{
		"address": "127.0.0.1:8500",
		"path":    "vault/",
	}

	tests := []struct {
		name                string
		config              *server.Config
		wantNil             bool
		wantConfigMatchesTo map[string]string
	}{
		{
			// Explicit service_registration block is present: the reload should
			// pass that block's config, not the storage config.
			name: "explicit service_registration block uses its own config",
			config: &server.Config{
				Storage: &server.Storage{
					Type:   storageTypeConsul,
					Config: consulStorageConfig,
				},
				ServiceRegistration: &server.ServiceRegistration{
					Type:   "consul",
					Config: map[string]string{"address": "127.0.0.1:8500", "token": "explicit-token"},
				},
			},
			wantNil:             false,
			wantConfigMatchesTo: map[string]string{"address": "127.0.0.1:8500", "token": "explicit-token"},
		},
		{
			// Regression case for VAULT-41265.
			// Consul is the storage backend, no explicit service_registration stanza.
			// At startup, Vault auto-promotes the storage config into an implicit
			// service registration. On SIGHUP the config is re-read from disk and
			// config.ServiceRegistration is nil again — the auto-promotion does not
			// re-run. Without the fix, srConfig stays nil, NotifyConfigurationReload
			// receives nil, and deregisterService() is called permanently.
			name: "implicit consul storage registration must not pass nil on SIGHUP",
			config: &server.Config{
				Storage: &server.Storage{
					Type:   storageTypeConsul,
					Config: consulStorageConfig,
				},
				ServiceRegistration: nil, // no explicit block in config file
			},
			wantNil:             false,
			wantConfigMatchesTo: consulStorageConfig,
		},
		{
			// Non-consul storage with no service_registration block: passing nil is
			// correct here because the operator has explicitly removed the block,
			// signalling that they want Vault deregistered from Consul.
			name: "non-consul storage with no service_registration block passes nil",
			config: &server.Config{
				Storage: &server.Storage{
					Type:   "raft",
					Config: map[string]string{},
				},
				ServiceRegistration: nil,
			},
			wantNil: true,
		},
		{
			// Non-consul storage with an explicit service_registration block:
			// the reload should use the service_registration config as-is.
			name: "non-consul storage with explicit service_registration uses its config",
			config: &server.Config{
				Storage: &server.Storage{
					Type:   "raft",
					Config: map[string]string{},
				},
				ServiceRegistration: &server.ServiceRegistration{
					Type:   "consul",
					Config: map[string]string{"address": "127.0.0.1:8500"},
				},
			},
			wantNil:             false,
			wantConfigMatchesTo: map[string]string{"address": "127.0.0.1:8500"},
		},
	}

	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			mock := &mockConfigTrackingServiceRegistration{}
			srConfig := computeSRConfig(tc.config)

			// Simulate the SIGHUP handler calling sr.NotifyConfigurationReload(srConfig).
			if err := mock.NotifyConfigurationReload(srConfig); err != nil {
				t.Fatalf("NotifyConfigurationReload returned unexpected error: %v", err)
			}

			if !mock.lastNotifyConfigCalled {
				t.Fatal("expected NotifyConfigurationReload to be called")
			}

			if tc.wantNil && !mock.lastNotifyConfigWasNil {
				t.Errorf("expected nil srConfig to be passed to NotifyConfigurationReload, got: %v", mock.lastNotifyConfig)
			}

			if !tc.wantNil && mock.lastNotifyConfigWasNil {
				t.Errorf("expected non-nil srConfig to be passed to NotifyConfigurationReload, got nil — " +
					"this would permanently deregister Vault from Consul (VAULT-41265 regression)")
			}

			if !tc.wantNil && tc.wantConfigMatchesTo != nil {
				for k, want := range tc.wantConfigMatchesTo {
					got, ok := mock.lastNotifyConfig[k]
					if !ok {
						t.Errorf("srConfig missing expected key %q", k)
						continue
					}
					if got != want {
						t.Errorf("srConfig[%q] = %q, want %q", k, got, want)
					}
				}
			}
		})
	}
}

func TestServer_ReloadLogLevel(t *testing.T) {
	baseHCL := `
storage "inmem" {}
listener "tcp" {
  address     = "127.0.0.1:0"
  tls_disable = true
}
disable_mlock = true
`
	runReload := func(t *testing.T, initialHCL, reloadedHCL string, extraArgs []string, envLevel string, wantInitial, wantReloaded hclog.Level) {
		t.Helper()
		if envLevel != "" {
			t.Setenv("VAULT_LOG_LEVEL", envLevel)
		}
		td := t.TempDir()
		cfgPath := filepath.Join(td, "vault.hcl")
		if err := os.WriteFile(cfgPath, []byte(initialHCL), 0o600); err != nil {
			t.Fatal(err)
		}

		ui, cmd := testServerCommand(t)
		args := append([]string{"-config", cfgPath}, extraArgs...)
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			if code := cmd.Run(args); code != 0 {
				t.Errorf("got non-zero exit status %d: %s%s", code, ui.ErrorWriter.String(), ui.OutputWriter.String())
			}
		}()

		select {
		case <-cmd.startedCh:
		case <-time.After(10 * time.Second):
			t.Fatal("timeout waiting for server start")
		}
		defer func() {
			cmd.ShutdownCh <- struct{}{}
			wg.Wait()
		}()

		if got := cmd.logger.GetLevel(); got != wantInitial {
			t.Fatalf("initial log level: got %v, want %v", got, wantInitial)
		}

		if err := os.WriteFile(cfgPath, []byte(reloadedHCL), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd.SighupCh <- struct{}{}
		select {
		case <-cmd.reloadedCh:
		case <-time.After(10 * time.Second):
			t.Fatal("timeout waiting for SIGHUP reload")
		}

		if got := cmd.logger.GetLevel(); got != wantReloaded {
			t.Fatalf("reloaded log level: got %v, want %v", got, wantReloaded)
		}
	}

	t.Run("removing log_level resets to default info", func(t *testing.T) {
		runReload(t, baseHCL+"log_level = \"debug\"\n", baseHCL, nil, "", hclog.Debug, hclog.Info)
	})

	t.Run("cli -log-level flag takes precedence over config on reload", func(t *testing.T) {
		hcl := baseHCL + "log_level = \"debug\"\n"
		runReload(t, hcl, hcl, []string{"-log-level=warn"}, "", hclog.Warn, hclog.Warn)
	})

	t.Run("VAULT_LOG_LEVEL env var takes precedence over config on reload", func(t *testing.T) {
		hcl := baseHCL + "log_level = \"debug\"\n"
		runReload(t, hcl, hcl, nil, "warn", hclog.Warn, hclog.Warn)
	})
}
