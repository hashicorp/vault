// Copyright IBM Corp. 2026
// SPDX-License-Identifier: BUSL-1.1

package policy

import (
	"encoding/base64"
	"encoding/json"
	"testing"

	"github.com/hashicorp/vault/api"
	"github.com/hashicorp/vault/builtin/logical/transit"
	"github.com/hashicorp/vault/helper/testhelpers/minimal"
	"github.com/hashicorp/vault/sdk/helper/keysutil"
	"github.com/hashicorp/vault/sdk/logical"
	"github.com/hashicorp/vault/vault"
	"github.com/stretchr/testify/require"
)

// restrictedRestorePolicy lets a delegate restore a Transit backup only under
// the key name "application-key", by pinning the "name" body parameter with
// allowed_parameters.
const restrictedRestorePolicy = `
path "transit/restore" {
	capabilities = ["update"]
	required_parameters = ["name"]
	allowed_parameters = {
		"name"   = ["application-key"]
		"backup" = []
		"force"  = []
	}
}
`

// TestACLAllowedParameters_EmptyString verifies how an empty or separator-only
// string value is evaluated against allowed_parameters. An empty string parses
// to zero comma-separated elements, and it must not automatically satisfy a
// non-empty allowed list, because endpoints such as Transit restore treat an
// empty value as "unset" and substitute a different effective value. An empty
// string must still be accepted when the allowed list is empty or explicitly
// contains it.
func TestACLAllowedParameters_EmptyString(t *testing.T) {
	t.Parallel()

	cluster := minimal.NewTestSoloCluster(t, nil)
	root := cluster.Cores[0].Client

	// KV v1 accepts arbitrary keys, so any permission_denied below comes from
	// the ACL check rather than from endpoint validation.
	require.NoError(t, root.Sys().Mount("kv", &api.MountInput{Type: "kv"}))
	require.NoError(t, root.Sys().PutPolicy("pinned-writer", `
path "kv/pinned/*" {
	capabilities = ["create", "update"]
	allowed_parameters = {
		"pinned"         = ["application-key", "other-key"]
		"explicit_empty" = ["", "application-key"]
		"any_value"      = []
	}
}
`))
	secret, err := root.Auth().Token().Create(&api.TokenCreateRequest{Policies: []string{"pinned-writer"}})
	require.NoError(t, err)
	require.NotNil(t, secret.Auth)
	delegated, err := root.Clone()
	require.NoError(t, err)
	delegated.SetToken(secret.Auth.ClientToken)

	tests := map[string]struct {
		data   map[string]interface{}
		denied bool
	}{
		"empty_string_denied_by_pinned_list": {
			data:   map[string]interface{}{"pinned": ""},
			denied: true,
		},
		"whitespace_only_denied_by_pinned_list": {
			data:   map[string]interface{}{"pinned": "  "},
			denied: true,
		},
		"separator_only_denied_by_pinned_list": {
			data:   map[string]interface{}{"pinned": ","},
			denied: true,
		},
		"empty_string_alongside_allowed_param_denied": {
			data:   map[string]interface{}{"pinned": "", "any_value": "x"},
			denied: true,
		},
		"empty_list_denied_by_pinned_list": {
			data:   map[string]interface{}{"pinned": []interface{}{}},
			denied: true,
		},
		"unlisted_value_denied": {
			data:   map[string]interface{}{"pinned": "victim-key"},
			denied: true,
		},
		"listed_value_allowed": {
			data: map[string]interface{}{"pinned": "application-key"},
		},
		"listed_values_comma_separated_allowed": {
			data: map[string]interface{}{"pinned": "application-key, other-key"},
		},
		"empty_string_allowed_when_listed_explicitly": {
			data: map[string]interface{}{"explicit_empty": ""},
		},
		"empty_string_allowed_by_empty_allowed_list": {
			data: map[string]interface{}{"any_value": ""},
		},
		"empty_list_allowed_by_empty_allowed_list": {
			data: map[string]interface{}{"any_value": []interface{}{}},
		},
		"list_of_listed_values_allowed": {
			data: map[string]interface{}{"pinned": []interface{}{"application-key", "other-key"}},
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := delegated.Logical().Write("kv/pinned/"+name, tc.data)
			if tc.denied {
				require.ErrorContains(t, err, "permission denied")
				return
			}
			require.NoError(t, err)
		})
	}
}

// TestACLAllowedParameters_EmptyStringCannotBypassPinnedTransitRestoreName
// verifies that a delegate whose allowed_parameters pin the Transit restore
// "name" cannot submit name="" to restore a backup under the name embedded in
// the backup.
func TestACLAllowedParameters_EmptyStringCannotBypassPinnedTransitRestoreName(t *testing.T) {
	t.Parallel()

	cluster := minimal.NewTestSoloCluster(t, &vault.CoreConfig{
		LogicalBackends: map[string]logical.Factory{
			"transit": transit.Factory,
		},
	})
	client := cluster.Cores[0].Client

	require.NoError(t, client.Sys().Mount("transit", &api.MountInput{Type: "transit"}))

	_, err := client.Logical().Write("transit/keys/victim-key", map[string]interface{}{
		"type": "aes256-gcm96",
	})
	require.NoError(t, err)

	_, err = client.Logical().Write("transit/keys/source-key", map[string]interface{}{
		"type":       "aes256-gcm96",
		"exportable": true,
	})
	require.NoError(t, err)
	_, err = client.Logical().Write("transit/keys/source-key/config", map[string]interface{}{
		"allow_plaintext_backup": true,
	})
	require.NoError(t, err)

	plaintext := base64.StdEncoding.EncodeToString([]byte("victim secret"))
	encrypted, err := client.Logical().Write("transit/encrypt/victim-key", map[string]interface{}{
		"plaintext": plaintext,
	})
	require.NoError(t, err)
	victimCiphertext := encrypted.Data["ciphertext"].(string)

	// Rename the embedded policy so the backup of source-key targets victim-key.
	backupResp, err := client.Logical().Read("transit/backup/source-key")
	require.NoError(t, err)
	backupBytes, err := base64.StdEncoding.DecodeString(backupResp.Data["backup"].(string))
	require.NoError(t, err)
	var keyData keysutil.KeyData
	require.NoError(t, json.Unmarshal(backupBytes, &keyData))
	keyData.Policy.Name = "victim-key"
	renamedBytes, err := json.Marshal(keyData)
	require.NoError(t, err)
	backupNamingVictim := base64.StdEncoding.EncodeToString(renamedBytes)

	require.NoError(t, client.Sys().PutPolicy("restorer", restrictedRestorePolicy))
	secret, err := client.Auth().Token().Create(&api.TokenCreateRequest{
		Policies: []string{"restorer"},
	})
	require.NoError(t, err)

	restorer, err := client.Clone()
	require.NoError(t, err)
	restorer.SetToken(secret.Auth.ClientToken)

	// Omitting name entirely is rejected by required_parameters, so the bypass
	// depends only on the explicit empty string.
	_, err = restorer.Logical().Write("transit/restore", map[string]interface{}{
		"backup": backupNamingVictim,
		"force":  true,
	})
	require.Error(t, err, "a missing name must be denied")
	require.Contains(t, err.Error(), "permission denied")

	_, err = restorer.Logical().Write("transit/restore", map[string]interface{}{
		"name":   "",
		"backup": backupNamingVictim,
		"force":  true,
	})
	require.Error(t, err, "an empty name must not satisfy the pinned allowed_parameters")
	require.Contains(t, err.Error(), "permission denied")

	// The victim key must still decrypt its original ciphertext.
	decrypted, err := client.Logical().Write("transit/decrypt/victim-key", map[string]interface{}{
		"ciphertext": victimCiphertext,
	})
	require.NoError(t, err)
	require.Equal(t, plaintext, decrypted.Data["plaintext"])
}
