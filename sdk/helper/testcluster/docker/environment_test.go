// Copyright IBM Corp. 2016, 2025
// SPDX-License-Identifier: MPL-2.0

package docker

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestIsVaultServerStartedLine verifies that only Vault's post-listener startup
// banner triggers TLS file refresh, ignoring early config parsing warnings.
func TestIsVaultServerStartedLine(t *testing.T) {
	t.Parallel()

	require.False(t, isVaultServerStartedLine("WARNING: Request Limiter configuration is no longer supported; overriding server configuration to disable"))
	require.False(t, isVaultServerStartedLine("==> Vault server configuration:"))
	require.False(t, isVaultServerStartedLine(""))
	require.True(t, isVaultServerStartedLine("==> Vault server started! Log data will stream in below:"))
}

// TestWaitForServerReady verifies that waitForServerReady returns immediately
// when readyCh is closed and respects context cancellation when startup stalls.
func TestWaitForServerReady(t *testing.T) {
	t.Parallel()

	node := &DockerClusterNode{}

	readyCh := make(chan struct{})
	close(readyCh)
	require.NoError(t, node.waitForServerReady(context.Background(), "cid", readyCh))

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	err := node.waitForServerReady(ctx, "cid", make(chan struct{}))
	require.ErrorIs(t, err, context.DeadlineExceeded)
}

func TestSettingEnvsToContainer(t *testing.T) {
	expectedEnv := "TEST_ENV=value1"
	expectedEnv2 := "TEST_ENV2=value2"
	opts := &DockerClusterOptions{
		ImageRepo:    "hashicorp/vault",
		ImageTag:     "latest",
		Envs:         []string{expectedEnv, expectedEnv2},
		DisableMlock: true,
	}
	cluster := NewTestDockerCluster(t, opts)
	defer cluster.Cleanup()

	envs := cluster.GetActiveClusterNode().Container.Config.Env

	if !findEnv(envs, expectedEnv) {
		t.Errorf("Missing ENV variable: %s", expectedEnv)
	}
	if !findEnv(envs, expectedEnv2) {
		t.Errorf("Missing ENV variable: %s", expectedEnv2)
	}
}

func findEnv(envs []string, env string) bool {
	for _, e := range envs {
		if e == env {
			return true
		}
	}
	return false
}
