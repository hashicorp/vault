// Copyright IBM Corp. 2016, 2025
// SPDX-License-Identifier: BUSL-1.1

package transit

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/hashicorp/vault/helper/testhelpers"
	"github.com/hashicorp/vault/sdk/helper/keysutil"
	"github.com/hashicorp/vault/sdk/logical"
	"github.com/stretchr/testify/require"
)

func TestTransit_Restore(t *testing.T) {
	// Test setup:
	// - Create a key
	// - Configure it to be exportable, allowing deletion, and backups
	// - Capture backup
	// - Delete key
	// - Run test cases
	//
	// Each test case should start with no key present. If the 'Seed' parameter is
	// in the struct, we'll start by restoring it (without force) to run that test
	// as if the key already existed

	keyType := "aes256-gcm96"
	b, s, obsRecorder := createBackendWithObservationRecorder(t)
	keyName := testhelpers.RandomWithPrefix("my-key")

	// Create a key
	keyReq := &logical.Request{
		Path:      "keys/" + keyName,
		Operation: logical.UpdateOperation,
		Storage:   s,
		Data: map[string]interface{}{
			"type":       keyType,
			"exportable": true,
		},
	}
	resp, err := b.HandleRequest(context.Background(), keyReq)
	if err != nil || (resp != nil && resp.IsError()) {
		t.Fatalf("resp: %#v\nerr: %v", resp, err)
	}

	// Configure the key to allow its deletion and backup
	configReq := &logical.Request{
		Path:      fmt.Sprintf("keys/%s/config", keyName),
		Operation: logical.UpdateOperation,
		Storage:   s,
		Data: map[string]interface{}{
			"deletion_allowed":       true,
			"allow_plaintext_backup": true,
		},
	}
	resp, err = b.HandleRequest(context.Background(), configReq)
	if err != nil || (resp != nil && resp.IsError()) {
		t.Fatalf("resp: %#v\nerr: %v", resp, err)
	}

	// Take a backup of the key
	backupReq := &logical.Request{
		Path:      "backup/" + keyName,
		Operation: logical.ReadOperation,
		Storage:   s,
	}
	resp, err = b.HandleRequest(context.Background(), backupReq)
	if err != nil || (resp != nil && resp.IsError()) {
		t.Fatalf("resp: %#v\nerr: %v", resp, err)
	}

	backupKey := resp.Data["backup"].(string)
	if backupKey == "" {
		t.Fatal("failed to get a backup")
	}

	// Delete the key to start test cases with clean slate
	keyReq.Operation = logical.DeleteOperation
	resp, err = b.HandleRequest(context.Background(), keyReq)
	if err != nil || (resp != nil && resp.IsError()) {
		t.Fatalf("resp: %#v\nerr: %v", resp, err)
	}

	// helper func to get a pointer value for a boolean
	boolPtr := func(b bool) *bool {
		return &b
	}

	testCases := []struct {
		Name string
		// Seed dermines if we start the test by restoring the initial backup we
		// took, to test a restore operation based on the key existing or not
		Seed bool
		// Force is a pointer to differentiate between default false and given false
		Force *bool
		// The error we expect, if any
		ExpectedErr error
		// ExpectedRespErr is true when the restore should fail with an error
		// *response* (HTTP 400) instead of a raw error (HTTP 500), e.g. when
		// the key already exists and force was not given
		ExpectedRespErr bool

		// RestoreName is used to restore the key to a differnt name
		RestoreName string
	}{
		{
			// key does not already exist
			Name: "Default restore",
		},
		{
			// key already exists: restoring without force is a client error,
			// reported as an error response (HTTP 400) rather than a raw
			// error (HTTP 500)
			Name:            "Restore-without-force",
			Seed:            true,
			ExpectedRespErr: true,
		},
		{
			// key already exists, use force to force a restore
			Name:  "Restore-with-force",
			Seed:  true,
			Force: boolPtr(true),
		},
		{
			// using force shouldn't matter if the key doesn't exist
			Name:  "Restore-with-force-no-seed",
			Force: boolPtr(true),
		},
		{
			// key already exists, restore to new name
			Name:        "Restore-new-name",
			Seed:        true,
			RestoreName: "new-key",
		},
		{
			// key already exists, restore to bad path, should error
			Name:        "Restore-new-name-bad-path",
			Seed:        true,
			RestoreName: "sub/path/new-key",
			ExpectedErr: ErrInvalidKeyName,
		},
		{
			// using force shouldn't matter if the restore key name is different
			Name:        "Restore-with-force-seed-new-name",
			Seed:        true,
			Force:       boolPtr(true),
			RestoreName: "other-key",
		},
		{
			// using force shouldn't matter if the restore key name is different
			Name:        "Restore-with-out-force-seed-new-name",
			Seed:        true,
			Force:       boolPtr(false),
			RestoreName: "other-key",
		},
		{
			// using force shouldn't matter if the key doesn't exist
			Name:  "Restore-force-false",
			Force: boolPtr(false),
		},
		{
			// using false force should still fail with an error response
			Name:            "Restore-force-false",
			Seed:            true,
			Force:           boolPtr(false),
			ExpectedRespErr: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.Name, func(t *testing.T) {
			var resp *logical.Response
			var err error
			if tc.Seed {
				// restore our key to test a pre-existing key
				seedRestoreReq := &logical.Request{
					Path:      "restore",
					Operation: logical.UpdateOperation,
					Storage:   s,
					Data: map[string]interface{}{
						"backup": backupKey,
					},
				}

				resp, err := b.HandleRequest(context.Background(), seedRestoreReq)
				if resp != nil && resp.IsError() {
					t.Fatalf("resp: %#v\nerr: %v", resp, err)
				}
				if err != nil && tc.ExpectedErr == nil {
					t.Fatalf("did not expect an error in SeedKey restore: %s", err)
				}
			}

			restorePath := "restore"
			if tc.RestoreName != "" {
				restorePath = fmt.Sprintf("%s/%s", restorePath, tc.RestoreName)
			}

			restoreReq := &logical.Request{
				Path:      restorePath,
				Operation: logical.UpdateOperation,
				Storage:   s,
				Data: map[string]interface{}{
					"backup": backupKey,
				},
			}

			if tc.Force != nil {
				restoreReq.Data["force"] = *tc.Force
			}

			resp, err = b.HandleRequest(context.Background(), restoreReq)
			if tc.ExpectedRespErr {
				// A client error must come back as an error response
				// (HTTP 400), not a raw error (HTTP 500)
				if err != nil {
					t.Fatalf("expected an error response, got raw error: %s", err)
				}
				if resp == nil || !resp.IsError() {
					t.Fatalf("expected an error response, got resp: %#v", resp)
				}
				if !strings.Contains(resp.Error().Error(), "already exists") {
					t.Fatalf("expected 'already exists' in error response, got: %s", resp.Error())
				}
			} else {
				if resp != nil && resp.IsError() {
					t.Fatalf("resp: %#v\nerr: %v", resp, err)
				}
				if err == nil && tc.ExpectedErr != nil {
					t.Fatalf("expected an error, but got none")
				}
				if err != nil && tc.ExpectedErr == nil {
					t.Fatalf("unexpected error:%s", err)
				}

				if err != nil && tc.ExpectedErr != nil {
					if err.Error() != tc.ExpectedErr.Error() {
						t.Fatalf("expected error: (%s), got: (%s)", tc.ExpectedErr.Error(), err.Error())
					}
				}
			}

			readKeyName := keyName
			if tc.RestoreName != "" {
				readKeyName = tc.RestoreName
			}

			if tc.ExpectedErr == nil && !tc.ExpectedRespErr {
				obs := obsRecorder.LastObservationOfType(ObservationTypeTransitKeyRestore)
				require.NotNil(t, obs)
				require.Equal(t, obs.Data["key_name"], readKeyName)
				force := false
				if tc.Force != nil {
					force = *tc.Force
				}
				require.Equal(t, obs.Data["force"], force)
			}
			// read the key and make sure it's there
			readReq := &logical.Request{
				Path:      "keys/" + readKeyName,
				Operation: logical.ReadOperation,
				Storage:   s,
			}

			resp, _ = b.HandleRequest(context.Background(), readReq)
			if resp != nil && resp.IsError() {
				t.Fatalf("resp: %#v\nerr: %v", resp, err)
			}

			if tc.ExpectedErr == nil && resp == nil {
				t.Fatal("expected to find a key, but got none")
			}

			// cleanup / delete key after each run
			keyReq.Operation = logical.DeleteOperation
			resp, err = b.HandleRequest(context.Background(), keyReq)
			if err != nil || (resp != nil && resp.IsError()) {
				t.Fatalf("resp: %#v\nerr: %v", resp, err)
			}

			// cleanup / delete restore key after each run, if it was created
			if tc.RestoreName != "" && tc.ExpectedErr == nil {
				readReq.Operation = logical.DeleteOperation
				resp, err = b.HandleRequest(context.Background(), readReq)
				if err != nil || (resp != nil && resp.IsError()) {
					t.Fatalf("resp: %#v\nerr: %v", resp, err)
				}
			}
		})
	}
}

// TestTransit_RestoreInvalidEmbeddedFields verifies that a backup with invalid
// embedded fields is rejected by the restore endpoint and leaves existing keys
// intact.
func TestTransit_RestoreInvalidEmbeddedFields(t *testing.T) {
	t.Parallel()

	b, s, _ := createBackendWithObservationRecorder(t)
	ctx := context.Background()

	existingKeyName := testhelpers.RandomWithPrefix("existing-key")
	sourceKeyName := testhelpers.RandomWithPrefix("source-key")

	// Create the existing key and encrypt data with it so we can verify it
	// is not overwritten.
	resp, err := b.HandleRequest(ctx, &logical.Request{
		Path:      "keys/" + existingKeyName,
		Operation: logical.UpdateOperation,
		Storage:   s,
		Data:      map[string]interface{}{"type": "aes256-gcm96"},
	})
	require.NoError(t, err)
	require.False(t, resp != nil && resp.IsError(), "creating existing key: %v", resp)

	// Create and configure the source key to allow plaintext backup.
	resp, err = b.HandleRequest(ctx, &logical.Request{
		Path:      "keys/" + sourceKeyName,
		Operation: logical.UpdateOperation,
		Storage:   s,
		Data:      map[string]interface{}{"type": "aes256-gcm96", "exportable": true},
	})
	require.NoError(t, err)
	require.False(t, resp != nil && resp.IsError(), "creating source key: %v", resp)

	resp, err = b.HandleRequest(ctx, &logical.Request{
		Path:      "keys/" + sourceKeyName + "/config",
		Operation: logical.UpdateOperation,
		Storage:   s,
		Data:      map[string]interface{}{"allow_plaintext_backup": true},
	})
	require.NoError(t, err)
	require.False(t, resp != nil && resp.IsError(), "configuring source key: %v", resp)

	// Take a backup of the source key.
	backupResp, err := b.HandleRequest(ctx, &logical.Request{
		Path:      "backup/" + sourceKeyName,
		Operation: logical.ReadOperation,
		Storage:   s,
	})
	require.NoError(t, err)
	require.False(t, backupResp != nil && backupResp.IsError(), "backing up source key: %v", backupResp)
	backupBytes, err := base64.StdEncoding.DecodeString(backupResp.Data["backup"].(string))
	require.NoError(t, err)

	newKeyName := testhelpers.RandomWithPrefix("new-key")

	testCases := []struct {
		name           string
		modifyKeyData  func(*keysutil.KeyData)
		expectedErrMsg string // empty means the restore should succeed
	}{
		{
			name: "valid canonical name",
			modifyKeyData: func(kd *keysutil.KeyData) {
				kd.Policy.Name = newKeyName
			},
		},
		{
			name: "empty name",
			modifyKeyData: func(kd *keysutil.KeyData) {
				kd.Policy.Name = ""
			},
			expectedErrMsg: "invalid key name",
		},
		{
			name: "slash-prefixed name",
			modifyKeyData: func(kd *keysutil.KeyData) {
				kd.Policy.Name = "/" + existingKeyName
			},
			expectedErrMsg: "invalid key name",
		},
		{
			name: "path traversal name",
			modifyKeyData: func(kd *keysutil.KeyData) {
				kd.Policy.Name = "x/../" + existingKeyName
			},
			expectedErrMsg: "invalid key name",
		},
		{
			name: "dot-dot name with storage prefix",
			modifyKeyData: func(kd *keysutil.KeyData) {
				kd.Policy.Name = ".."
				kd.Policy.StoragePrefix = "policy/" + existingKeyName
			},
			expectedErrMsg: "unsupported storage prefix",
		},
		{
			name: "dot name",
			modifyKeyData: func(kd *keysutil.KeyData) {
				kd.Policy.Name = "."
			},
			expectedErrMsg: "invalid key name",
		},
		{
			name: "non-empty storage prefix",
			modifyKeyData: func(kd *keysutil.KeyData) {
				kd.Policy.StoragePrefix = "policy/" + existingKeyName
			},
			expectedErrMsg: "unsupported storage prefix",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			var keyData keysutil.KeyData
			require.NoError(t, json.Unmarshal(backupBytes, &keyData))
			tc.modifyKeyData(&keyData)
			modifiedBytes, err := json.Marshal(keyData)
			require.NoError(t, err)
			modifiedB64 := base64.StdEncoding.EncodeToString(modifiedBytes)

			resp, err = b.HandleRequest(ctx, &logical.Request{
				Path:      "restore",
				Operation: logical.UpdateOperation,
				Storage:   s,
				Data:      map[string]interface{}{"backup": modifiedB64},
			})

			if tc.expectedErrMsg != "" {
				require.Error(t, err, "restore should have been rejected for case: %s", tc.name)
				require.Contains(t, err.Error(), tc.expectedErrMsg)
			} else {
				require.NoError(t, err)
				require.False(t, resp != nil && resp.IsError(), "restore failed for case: %s: %v", tc.name, resp)
			}

			// Confirm the existing key is intact by reading its metadata
			// directly from storage. The name field must still match the
			// original key name; an overwrite would leave a different name.
			p, err := keysutil.LoadPolicy(ctx, s, "policy/"+existingKeyName)
			require.NoError(t, err)
			require.NotNil(t, p, "existing key not found in storage")
			require.Equal(t, existingKeyName, p.Name, "existing key name must be unchanged")
		})
	}
}
