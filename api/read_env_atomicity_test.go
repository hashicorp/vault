// Copyright (c) HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package api

import "testing"

// TestConfig_ReadEnvironmentAtomicOnError verifies that a failed
// ReadEnvironment call does not leave the configuration partially updated.
func TestConfig_ReadEnvironmentAtomicOnError(t *testing.T) {
	t.Setenv(EnvVaultDisableRedirects, "true")
	t.Setenv(EnvVaultProxyAddr, "://bad")

	cfg := DefaultConfig()
	if cfg.DisableRedirects {
		t.Fatal("DefaultConfig should not apply VAULT_DISABLE_REDIRECTS when VAULT_PROXY_ADDR is invalid")
	}

	err := cfg.ReadEnvironment()
	if err == nil {
		t.Fatal("expected an error from the invalid VAULT_PROXY_ADDR")
	}
	if cfg.DisableRedirects {
		t.Fatalf("expected DisableRedirects to remain false on error, got true (err=%v)", err)
	}
}

func TestConfig_ReadEnvironmentDisableRedirects(t *testing.T) {
	t.Setenv(EnvVaultDisableRedirects, "true")

	cfg := DefaultConfig()
	if cfg.Error != nil {
		t.Fatalf("unexpected config error: %v", cfg.Error)
	}
	if err := cfg.ReadEnvironment(); err != nil {
		t.Fatalf("ReadEnvironment failed: %v", err)
	}
	if !cfg.DisableRedirects {
		t.Fatal("expected VAULT_DISABLE_REDIRECTS to be applied")
	}
}
