// Copyright IBM Corp. 2016, 2026
// SPDX-License-Identifier: BUSL-1.1

package configutil

import (
	"context"
	"errors"
	"os"
	"testing"

	wrapping "github.com/hashicorp/go-kms-wrapping/v2"
	"github.com/stretchr/testify/require"
)

// Clear inherited credentials even when testing a partial configuration. No
// unit test should connect to the developer's IAM or KMS account.
func clearHuaweiCloudEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"HUAWEICLOUD_REGION", "HUAWEICLOUD_PROJECT", "HUAWEICLOUD_ACCESS_KEY",
		"HUAWEICLOUD_SECRET_KEY", "HUAWEICLOUD_IDENTITY_ENDPOINT",
		"VAULT_HUAWEICLOUDKMS_SEAL_KEY_ID", "HUAWEICLOUDKMS_WRAPPER_KEY_ID",
	} {
		t.Setenv(key, "")
	}
}

func TestHuaweiCloudKMSConfig(t *testing.T) {
	clearHuaweiCloudEnv(t)
	seals, err := ParseKMSes(`
seal "huaweicloudkms" {
  region            = "cn-north-4"
  project           = "example-project"
  kms_key_id        = "file-key"
  identity_endpoint = "https://[2001:db8:0:0:0:0:2:1]:443/v3"
}`)
	require.NoError(t, err)
	require.Len(t, seals, 1)
	seal := seals[0]
	require.Equal(t, "huaweicloudkms", seal.Type)
	require.Equal(t, map[string]string{
		"region": "cn-north-4", "project": "example-project", "kms_key_id": "file-key",
		"identity_endpoint": "https://[2001:db8::2:1]:443/v3",
	}, seal.Config)

	t.Setenv("HUAWEICLOUD_REGION", "cn-east-3")
	t.Setenv("HUAWEICLOUD_PROJECT", "env-project")
	t.Setenv("HUAWEICLOUD_ACCESS_KEY", "example-ak")
	t.Setenv("HUAWEICLOUD_SECRET_KEY", "example-sk")
	t.Setenv("VAULT_HUAWEICLOUDKMS_SEAL_KEY_ID", "env-key")
	t.Setenv("HUAWEICLOUD_IDENTITY_ENDPOINT", "https://[2001:db8:0:0:0:0:0:2]/v3")
	require.NoError(t, mergeKMSEnvConfig(seal))
	require.Equal(t, map[string]string{
		"region": "cn-east-3", "project": "env-project", "kms_key_id": "env-key",
		"access_key": "example-ak", "secret_key": "example-sk",
		"identity_endpoint": "https://[2001:db8::2]/v3",
	}, seal.Config)
}

func TestHuaweiCloudKMSKeyAliases(t *testing.T) {
	clearHuaweiCloudEnv(t)
	t.Setenv("HUAWEICLOUDKMS_WRAPPER_KEY_ID", "wrapper-key")
	seal := &KMS{Type: "huaweicloudkms"}
	require.NoError(t, mergeKMSEnvConfig(seal))
	require.Equal(t, "wrapper-key", seal.Config["kms_key_id"])
	t.Setenv("VAULT_HUAWEICLOUDKMS_SEAL_KEY_ID", "wrapper-key")
	require.NoError(t, mergeKMSEnvConfig(seal))
	t.Setenv("VAULT_HUAWEICLOUDKMS_SEAL_KEY_ID", "different-key")
	_, err := ConfigureWrapper(seal, nil, nil, nil)
	require.ErrorContains(t, err, "conflicting")
	require.NotContains(t, err.Error(), "different-key")
}

func TestHuaweiCloudKMSConfigurationErrors(t *testing.T) {
	clearHuaweiCloudEnv(t)
	for _, tc := range []struct {
		name   string
		config map[string]string
		want   string
	}{
		{"missing key", nil, "kms_key_id"},
		{"missing region", map[string]string{"kms_key_id": "key"}, "region"},
		{"missing project", map[string]string{"region": "cn-north-4", "kms_key_id": "key"}, "project"},
		{"missing access key", map[string]string{"region": "cn-north-4", "project": "example", "kms_key_id": "key"}, "access_key"},
		{"missing secret key", map[string]string{"region": "cn-north-4", "project": "example", "kms_key_id": "key", "access_key": "sensitive"}, "secret_key"},
		{"insecure IAM", map[string]string{"identity_endpoint": "http://iam.example.test/v3"}, "HTTPS"},
		{"missing host", map[string]string{"identity_endpoint": "https:///v3"}, "HTTPS"},
		{"query", map[string]string{"identity_endpoint": "https://iam.example.test/v3?token=sensitive"}, "HTTPS"},
		{"fragment", map[string]string{"identity_endpoint": "https://iam.example.test/v3#sensitive"}, "HTTPS"},
		{"embedded credentials", map[string]string{"identity_endpoint": "https://user:sensitive@iam.example.test/v3"}, "HTTPS"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seal := &KMS{Type: "huaweicloudkms", Config: tc.config}
			info := map[string]string{}
			var keys []string
			wrapper, err := ConfigureWrapper(seal, &keys, &info, nil)
			require.ErrorContains(t, err, tc.want)
			require.NotContains(t, err.Error(), "sensitive")
			require.Nil(t, wrapper)
			require.Empty(t, keys)
			require.Empty(t, info)
		})
	}
}

func TestHuaweiCloudKMSRejectsInsecureEndpointOverride(t *testing.T) {
	clearHuaweiCloudEnv(t)
	t.Setenv("HUAWEICLOUD_IDENTITY_ENDPOINT", "http://iam.example.test/v3")
	seal := &KMS{Type: "huaweicloudkms", Config: map[string]string{
		"identity_endpoint": "https://iam.example.test/v3",
	}}
	// The wrapper reads the process environment even when called directly.
	_, _, err := GetHuaweiCloudKMSFunc(seal)
	require.ErrorContains(t, err, "HTTPS")
}

type recordingHuaweiCloudWrapper struct {
	wrapping.Wrapper
	opts []wrapping.Option
	cfg  *wrapping.WrapperConfig
	err  error
}

func (w *recordingHuaweiCloudWrapper) SetConfig(_ context.Context, opts ...wrapping.Option) (*wrapping.WrapperConfig, error) {
	w.opts = opts
	return w.cfg, w.err
}

func TestConfigureHuaweiCloudKMS(t *testing.T) {
	clearHuaweiCloudEnv(t)
	kms := &KMS{Type: "huaweicloudkms", Config: map[string]string{
		"region": "example-region", "project": "example-project", "kms_key_id": "example-id",
		"access_key": "unused", "secret_key": "unused",
	}}

	t.Run("options and safe metadata", func(t *testing.T) {
		w := &recordingHuaweiCloudWrapper{cfg: &wrapping.WrapperConfig{Metadata: map[string]string{
			"region": "region", "project": "project", "kms_key_id": "id",
			"secret_key": "excluded", "other": "excluded",
		}}}
		got, info, err := configureHuaweiCloudKMS(w, kms,
			wrapping.WithKeyId("caller-id"), wrapping.WithDisallowEnvVars(false))
		require.NoError(t, err)
		require.Same(t, w, got)
		opts, err := wrapping.GetOpts(w.opts...)
		require.NoError(t, err)
		require.True(t, opts.WithDisallowEnvVars)
		require.Equal(t, kms.Config, opts.WithConfigMap)
		require.Equal(t, "caller-id", opts.WithKeyId)
		require.Equal(t, map[string]string{
			"HuaweiCloud KMS Region":  "region",
			"HuaweiCloud KMS Project": "project",
			"HuaweiCloud KMS KeyID":   "id",
		}, info)
	})

	t.Run("no metadata", func(t *testing.T) {
		w := &recordingHuaweiCloudWrapper{}
		got, info, err := configureHuaweiCloudKMS(w, kms)
		require.NoError(t, err)
		require.Same(t, w, got)
		require.Empty(t, info)
	})

	t.Run("provider error", func(t *testing.T) {
		w := &recordingHuaweiCloudWrapper{err: errors.New("provider response body")}
		got, info, err := configureHuaweiCloudKMS(w, kms)
		require.NotEmpty(t, w.opts)
		require.Error(t, err)
		require.NotContains(t, err.Error(), w.err.Error())
		require.Nil(t, got)
		require.Empty(t, info)
	})
}

// TestAccHuaweiCloudKMSRoundTrip only uses an existing test CMK. Real KMS
// requests may incur charges, so require an explicit provider opt-in as well.
func TestAccHuaweiCloudKMSRoundTrip(t *testing.T) {
	if os.Getenv("VAULT_ACC") != "1" || os.Getenv("VAULT_ACC_HUAWEICLOUDKMS") != "1" {
		t.Skip("set VAULT_ACC=1 and VAULT_ACC_HUAWEICLOUDKMS=1 to use a test key")
	}
	ctx := t.Context()
	info := map[string]string{}
	var keys []string
	kms := &KMS{Type: "huaweicloudkms"}
	wrapper, err := ConfigureWrapper(kms, &keys, &info, nil)
	require.NoError(t, err)
	require.ElementsMatch(t, []string{
		"HuaweiCloud KMS Region", "HuaweiCloud KMS Project", "HuaweiCloud KMS KeyID",
	}, keys)
	require.True(t, info["HuaweiCloud KMS Region"] == os.Getenv("HUAWEICLOUD_REGION"), "unexpected region")
	require.True(t, info["HuaweiCloud KMS Project"] == os.Getenv("HUAWEICLOUD_PROJECT"), "unexpected project")
	require.True(t, info["HuaweiCloud KMS KeyID"] == kms.Config["kms_key_id"], "unexpected key ID")
	plaintext := []byte("Vault auto-unseal acceptance test")
	blob, err := wrapper.Encrypt(ctx, plaintext)
	if err != nil {
		t.Fatal("Huawei Cloud KMS encryption failed")
	}
	// A fresh wrapper must be able to unwrap data from the previous one.
	restarted, err := ConfigureWrapper(&KMS{Type: "huaweicloudkms"}, nil, nil, nil)
	require.NoError(t, err)
	got, err := restarted.Decrypt(ctx, blob)
	if err != nil {
		t.Fatal("Huawei Cloud KMS decryption failed")
	}
	require.Equal(t, plaintext, got)
}
