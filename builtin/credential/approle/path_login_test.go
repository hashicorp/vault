// Copyright IBM Corp. 2016, 2025
// SPDX-License-Identifier: BUSL-1.1

package approle

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/vault/sdk/logical"
	"github.com/stretchr/testify/require"
)

type expireSecretIDOnSecondReadStorage struct {
	logical.Storage
	entryKey  string
	readCount int
}

func (s *expireSecretIDOnSecondReadStorage) Get(ctx context.Context, key string) (*logical.StorageEntry, error) {
	entry, err := s.Storage.Get(ctx, key)
	if err != nil || entry == nil || key != s.entryKey {
		return entry, err
	}

	s.readCount++
	if s.readCount != 2 {
		return entry, nil
	}

	secretIDEntry, err := decodeSecretIDStorageEntry(entry)
	if err != nil {
		return nil, err
	}
	secretIDEntry.ExpirationTime = time.Now().Add(-time.Minute)

	expiredEntry, err := logical.StorageEntryJSON(key, secretIDEntry)
	if err != nil {
		return nil, err
	}
	expiredEntry.SealWrap = entry.SealWrap
	return expiredEntry, nil
}

func TestAppRole_BoundCIDRLogin(t *testing.T) {
	var resp *logical.Response
	var err error
	b, s := createBackendWithStorage(t)

	// Create a role with secret ID binding disabled and only bound cidr list
	// enabled
	resp = b.requestNoErr(t, &logical.Request{
		Path:      "role/testrole",
		Operation: logical.CreateOperation,
		Data: map[string]interface{}{
			"bind_secret_id":    false,
			"bound_cidr_list":   []string{"127.0.0.1/8"},
			"token_bound_cidrs": []string{"10.0.0.0/8"},
		},
		Storage: s,
	})

	// Read the role ID
	resp = b.requestNoErr(t, &logical.Request{
		Path:      "role/testrole/role-id",
		Operation: logical.ReadOperation,
		Storage:   s,
	})

	roleID := resp.Data["role_id"]

	// Fill in the connection information and login with just the role ID
	resp = b.requestNoErr(t, &logical.Request{
		Path:      "login",
		Operation: logical.UpdateOperation,
		Data: map[string]interface{}{
			"role_id": roleID,
		},
		Storage:    s,
		Connection: &logical.Connection{RemoteAddr: "127.0.0.1"},
	})

	if resp.Auth == nil {
		t.Fatal("expected login to succeed")
	}
	if len(resp.Auth.BoundCIDRs) != 1 {
		t.Fatal("bad token bound cidrs")
	}
	if resp.Auth.BoundCIDRs[0].String() != "10.0.0.0/8" {
		t.Fatalf("bad: %s", resp.Auth.BoundCIDRs[0].String())
	}

	// Override with a secret-id value, verify it doesn't pass
	resp = b.requestNoErr(t, &logical.Request{
		Path:      "role/testrole",
		Operation: logical.UpdateOperation,
		Data: map[string]interface{}{
			"bind_secret_id": true,
		},
		Storage: s,
	})

	roleSecretIDReq := &logical.Request{
		Operation: logical.UpdateOperation,
		Path:      "role/testrole/secret-id",
		Storage:   s,
		Data: map[string]interface{}{
			"token_bound_cidrs": []string{"11.0.0.0/24"},
		},
	}
	resp, err = b.HandleRequest(context.Background(), roleSecretIDReq)
	if err == nil {
		t.Fatal("expected error due to mismatching subnet relationship")
	}

	roleSecretIDReq.Data["token_bound_cidrs"] = "10.0.0.0/24"
	resp = b.requestNoErr(t, roleSecretIDReq)

	secretID := resp.Data["secret_id"]

	resp = b.requestNoErr(t, &logical.Request{
		Path:      "login",
		Operation: logical.UpdateOperation,
		Data: map[string]interface{}{
			"role_id":   roleID,
			"secret_id": secretID,
		},
		Storage:    s,
		Connection: &logical.Connection{RemoteAddr: "127.0.0.1"},
	})

	if resp.Auth == nil {
		t.Fatal("expected login to succeed")
	}
	if len(resp.Auth.BoundCIDRs) != 1 {
		t.Fatal("bad token bound cidrs")
	}
	if resp.Auth.BoundCIDRs[0].String() != "10.0.0.0/24" {
		t.Fatalf("bad: %s", resp.Auth.BoundCIDRs[0].String())
	}
}

func TestAppRole_RoleLogin(t *testing.T) {
	var resp *logical.Response
	var err error
	b, storage := createBackendWithStorage(t)

	createRole(t, b, storage, "role1", "a,b,c")
	roleRoleIDReq := &logical.Request{
		Operation: logical.ReadOperation,
		Path:      "role/role1/role-id",
		Storage:   storage,
	}
	resp = b.requestNoErr(t, roleRoleIDReq)

	roleID := resp.Data["role_id"]

	roleSecretIDReq := &logical.Request{
		Operation: logical.UpdateOperation,
		Path:      "role/role1/secret-id",
		Storage:   storage,
	}
	resp = b.requestNoErr(t, roleSecretIDReq)

	secretID := resp.Data["secret_id"]

	loginData := map[string]interface{}{
		"role_id":   roleID,
		"secret_id": secretID,
	}
	loginReq := &logical.Request{
		Operation: logical.UpdateOperation,
		Path:      "login",
		Storage:   storage,
		Data:      loginData,
		Connection: &logical.Connection{
			RemoteAddr: "127.0.0.1",
		},
	}
	loginResp, err := b.HandleRequest(context.Background(), loginReq)
	if err != nil || (loginResp != nil && loginResp.IsError()) {
		t.Fatalf("err:%v resp:%#v", err, loginResp)
	}

	if loginResp.Auth == nil {
		t.Fatalf("expected a non-nil auth object in the response")
	}

	if loginResp.Auth.Metadata == nil {
		t.Fatalf("expected a non-nil metadata object in the response")
	}

	if val := loginResp.Auth.Metadata["role_name"]; val != "role1" {
		t.Fatalf("expected metadata.role_name to equal 'role1', got: %v", val)
	}

	if loginResp.Auth.Alias.Metadata == nil {
		t.Fatalf("expected a non-nil alias metadata object in the response")
	}

	if val := loginResp.Auth.Alias.Metadata["role_name"]; val != "role1" {
		t.Fatalf("expected metadata.alias.role_name to equal 'role1', got: %v", val)
	}

	// Test renewal
	renewReq := generateRenewRequest(storage, loginResp.Auth)

	resp, err = b.HandleRequest(context.Background(), renewReq)
	if err != nil || (resp != nil && resp.IsError()) {
		t.Fatalf("err:%v resp:%#v", err, resp)
	}

	if resp.Auth.TTL != 400*time.Second {
		t.Fatalf("expected period value from response to be 400s, got: %s", resp.Auth.TTL)
	}

	///
	// Test renewal with period
	///

	// Create role
	period := 600 * time.Second
	roleData := map[string]interface{}{
		"policies": "a,b,c",
		"period":   period.String(),
	}
	roleReq := &logical.Request{
		Operation: logical.CreateOperation,
		Path:      "role/" + "role-period",
		Storage:   storage,
		Data:      roleData,
	}
	resp = b.requestNoErr(t, roleReq)

	roleRoleIDReq = &logical.Request{
		Operation: logical.ReadOperation,
		Path:      "role/role-period/role-id",
		Storage:   storage,
	}
	resp = b.requestNoErr(t, roleRoleIDReq)

	roleID = resp.Data["role_id"]

	roleSecretIDReq = &logical.Request{
		Operation: logical.UpdateOperation,
		Path:      "role/role-period/secret-id",
		Storage:   storage,
	}
	resp = b.requestNoErr(t, roleSecretIDReq)

	secretID = resp.Data["secret_id"]

	loginData["role_id"] = roleID
	loginData["secret_id"] = secretID

	loginResp, err = b.HandleRequest(context.Background(), loginReq)
	if err != nil || (loginResp != nil && loginResp.IsError()) {
		t.Fatalf("err:%v resp:%#v", err, loginResp)
	}

	if loginResp.Auth == nil {
		t.Fatalf("expected a non-nil auth object in the response")
	}

	renewReq = generateRenewRequest(storage, loginResp.Auth)

	resp, err = b.HandleRequest(context.Background(), renewReq)
	if err != nil || (resp != nil && resp.IsError()) {
		t.Fatalf("err:%v resp:%#v", err, resp)
	}

	if resp.Auth.Period != period {
		t.Fatalf("expected period value of %d in the response, got: %s", period, resp.Auth.Period)
	}

	// Test input validation with secret_id that exceeds max length
	loginData["secret_id"] = strings.Repeat("a", maxHmacInputLength+1)

	loginReq = &logical.Request{
		Operation: logical.UpdateOperation,
		Path:      "login",
		Storage:   storage,
		Data:      loginData,
		Connection: &logical.Connection{
			RemoteAddr: "127.0.0.1",
		},
	}

	loginResp, err = b.HandleRequest(context.Background(), loginReq)

	expectedErr := "failed to create HMAC of secret_id"
	if loginResp != nil || err == nil || !strings.Contains(err.Error(), expectedErr) {
		t.Fatalf("expected login test to fail with error %q, resp: %#v, err: %v", expectedErr, loginResp, err)
	}
}

func generateRenewRequest(s logical.Storage, auth *logical.Auth) *logical.Request {
	renewReq := &logical.Request{
		Operation: logical.RenewOperation,
		Storage:   s,
		Auth:      &logical.Auth{},
	}
	renewReq.Auth.InternalData = auth.InternalData
	renewReq.Auth.Metadata = auth.Metadata
	renewReq.Auth.LeaseOptions = auth.LeaseOptions
	renewReq.Auth.Policies = auth.Policies
	renewReq.Auth.Period = auth.Period

	return renewReq
}

func TestAppRole_RoleResolve(t *testing.T) {
	b, storage := createBackendWithStorage(t)

	role := "role1"
	createRole(t, b, storage, role, "a,b,c")
	roleRoleIDReq := &logical.Request{
		Operation: logical.ReadOperation,
		Path:      "role/role1/role-id",
		Storage:   storage,
	}
	resp := b.requestNoErr(t, roleRoleIDReq)

	roleID := resp.Data["role_id"]

	roleSecretIDReq := &logical.Request{
		Operation: logical.UpdateOperation,
		Path:      "role/role1/secret-id",
		Storage:   storage,
	}
	resp = b.requestNoErr(t, roleSecretIDReq)

	secretID := resp.Data["secret_id"]

	loginData := map[string]interface{}{
		"role_id":   roleID,
		"secret_id": secretID,
	}
	loginReq := &logical.Request{
		Operation: logical.ResolveRoleOperation,
		Path:      "login",
		Storage:   storage,
		Data:      loginData,
		Connection: &logical.Connection{
			RemoteAddr: "127.0.0.1",
		},
	}

	resp = b.requestNoErr(t, loginReq)

	if resp.Data["role"] != role {
		t.Fatalf("Role was not as expected. Expected %s, received %s", role, resp.Data["role"])
	}
}

func TestAppRole_RoleDoesNotExist(t *testing.T) {
	var resp *logical.Response
	var err error
	b, storage := createBackendWithStorage(t)

	roleID := "roleDoesNotExist"

	loginData := map[string]interface{}{
		"role_id":   roleID,
		"secret_id": "secret",
	}
	loginReq := &logical.Request{
		Operation: logical.ResolveRoleOperation,
		Path:      "login",
		Storage:   storage,
		Data:      loginData,
		Connection: &logical.Connection{
			RemoteAddr: "127.0.0.1",
		},
	}

	resp, err = b.HandleRequest(context.Background(), loginReq)
	if resp == nil && !resp.IsError() {
		t.Fatalf("Response was not an error: err:%v resp:%#v", err, resp)
	}

	errString, ok := resp.Data["error"].(string)
	if !ok {
		t.Fatal("Error not part of response.")
	}

	if !strings.Contains(errString, "invalid role or secret ID") {
		t.Fatalf("Error was not due to invalid role ID. Error: %s", errString)
	}
}

func TestAppRole_LoginFailureDoesNotEchoSecretID(t *testing.T) {
	b, storage := createBackendWithStorage(t)

	roleName := "role-no-echo"
	b.requestNoErr(t, &logical.Request{
		Path:      "role/" + roleName,
		Operation: logical.CreateOperation,
		Storage:   storage,
		Data: map[string]interface{}{
			"bind_secret_id":     true,
			"secret_id_num_uses": 1,
		},
	})

	resp := b.requestNoErr(t, &logical.Request{
		Path:      "role/" + roleName + "/role-id",
		Operation: logical.ReadOperation,
		Storage:   storage,
	})
	roleID := resp.Data["role_id"]

	resp = b.requestNoErr(t, &logical.Request{
		Path:      "role/" + roleName + "/secret-id",
		Operation: logical.UpdateOperation,
		Storage:   storage,
	})
	secretID := resp.Data["secret_id"].(string)

	resp = b.requestNoErr(t, &logical.Request{
		Path:      "login",
		Operation: logical.UpdateOperation,
		Data: map[string]interface{}{
			"role_id":   roleID,
			"secret_id": secretID,
		},
		Storage: storage,
	})
	if resp.Auth == nil {
		t.Fatal("expected initial login to succeed")
	}

	resp, err := b.HandleRequest(context.Background(), &logical.Request{
		Path:      "login",
		Operation: logical.UpdateOperation,
		Data: map[string]interface{}{
			"role_id":   roleID,
			"secret_id": secretID,
		},
		Storage: storage,
	})
	if err != nil && err != logical.ErrInvalidCredentials {
		t.Fatal(err)
	}
	if resp == nil || !resp.IsError() {
		t.Fatalf("expected error due to consumed secret ID")
	}

	errString, ok := resp.Data["error"].(string)
	if !ok {
		t.Fatal("error not part of response")
	}
	if strings.Contains(errString, secretID) {
		t.Fatalf("error response must not contain secret_id, got: %q", errString)
	}
	if !strings.Contains(errString, "invalid role or secret ID") {
		t.Fatalf("unexpected error string: %q", errString)
	}
}

// TestAppRole_RoleLoginRejectsExpiredSecretID verifies that SecretID expiration
// is enforced during login rather than depending on periodic tidy cleanup.
func TestAppRole_RoleLoginRejectsExpiredSecretID(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name                   string
		secretIDNumberUses     int
		expireAfterInitialRead bool
	}{
		{
			name:               "unlimited use",
			secretIDNumberUses: 0,
		},
		{
			name:                   "single use expires while acquiring write lock",
			secretIDNumberUses:     1,
			expireAfterInitialRead: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()
			backend, storage := createBackendWithStorage(t)
			roleName := "expired-secret-id"

			backend.requestNoErr(t, &logical.Request{
				Path:      "role/" + roleName,
				Operation: logical.CreateOperation,
				Storage:   storage,
				Data: map[string]interface{}{
					"bind_secret_id":     true,
					"secret_id_num_uses": test.secretIDNumberUses,
				},
			})

			roleIDResponse := backend.requestNoErr(t, &logical.Request{
				Path:      "role/" + roleName + "/role-id",
				Operation: logical.ReadOperation,
				Storage:   storage,
			})
			roleID, ok := roleIDResponse.Data["role_id"].(string)
			require.True(t, ok, "role ID response should contain a string role_id")

			secretIDResponse := backend.requestNoErr(t, &logical.Request{
				Path:      "role/" + roleName + "/secret-id",
				Operation: logical.UpdateOperation,
				Storage:   storage,
			})
			secretID, ok := secretIDResponse.Data["secret_id"].(string)
			require.True(t, ok, "SecretID response should contain a string secret_id")

			role, err := backend.roleEntry(ctx, storage, roleName)
			require.NoError(t, err, "reading the AppRole should succeed")
			require.NotNil(t, role, "the AppRole storage entry should exist")

			secretIDHMAC, err := createHMAC(role.HMACKey, secretID)
			require.NoError(t, err, "creating the SecretID HMAC should succeed")
			roleNameHMAC, err := createHMAC(role.HMACKey, role.name)
			require.NoError(t, err, "creating the role name HMAC should succeed")

			secretIDEntry, err := backend.nonLockedSecretIDStorageEntry(
				ctx,
				storage,
				role.SecretIDPrefix,
				roleNameHMAC,
				secretIDHMAC,
			)
			require.NoError(t, err, "reading the SecretID storage entry should succeed")
			require.NotNil(t, secretIDEntry, "the SecretID storage entry should exist")

			secretIDEntry.ExpirationTime = time.Now().Add(-time.Minute)
			if test.expireAfterInitialRead {
				secretIDEntry.ExpirationTime = time.Now().Add(time.Minute)
			}
			err = backend.nonLockedSetSecretIDStorageEntry(
				ctx,
				storage,
				role.SecretIDPrefix,
				roleNameHMAC,
				secretIDHMAC,
				secretIDEntry,
			)
			require.NoError(t, err, "persisting the SecretID expiration should succeed")

			loginStorage := storage
			var expiringStorage *expireSecretIDOnSecondReadStorage
			if test.expireAfterInitialRead {
				expiringStorage = &expireSecretIDOnSecondReadStorage{
					Storage:  storage,
					entryKey: fmt.Sprintf("%s%s/%s", role.SecretIDPrefix, roleNameHMAC, secretIDHMAC),
				}
				loginStorage = expiringStorage
			}

			loginResponse, loginErr := backend.HandleRequest(ctx, &logical.Request{
				Path:      "login",
				Operation: logical.UpdateOperation,
				Storage:   loginStorage,
				Data: map[string]interface{}{
					"role_id":   roleID,
					"secret_id": secretID,
				},
			})

			require.ErrorIs(t, loginErr, logical.ErrInvalidCredentials, "an expired SecretID should be rejected as invalid credentials")
			require.NotNil(t, loginResponse, "an expired SecretID should return an error response")
			require.True(t, loginResponse.IsError(), "an expired SecretID response should be an error")
			require.Nil(t, loginResponse.Auth, "an expired SecretID should not issue authentication credentials")
			require.Equal(t, "invalid role or secret ID", loginResponse.Data["error"], "the error should not reveal that the SecretID expired")

			if expiringStorage != nil {
				require.Equal(t, 2, expiringStorage.readCount, "login should reload the limited-use SecretID after acquiring the write lock")
			}

			storedSecretIDEntry, err := backend.nonLockedSecretIDStorageEntry(
				ctx,
				storage,
				role.SecretIDPrefix,
				roleNameHMAC,
				secretIDHMAC,
			)
			require.NoError(t, err, "reading the rejected SecretID storage entry should succeed")
			require.NotNil(t, storedSecretIDEntry, "login should leave expired SecretID cleanup to tidy")
			require.Equal(
				t,
				test.secretIDNumberUses,
				storedSecretIDEntry.SecretIDNumUses,
				"rejecting an expired SecretID should not consume a use",
			)
		})
	}
}

// TestAppRole_RoleLogin_AliasMetadata tests that the alias metadata is correctly set
// in the role and that it is returned in the login response.
func TestAppRole_RoleLogin_AliasMetadata(t *testing.T) {
	b, storage := createBackendWithStorage(t)

	metadata := map[string]string{
		"key1": "value1",
		"key2": "value2",
	}

	// Create a role with token auth metadata
	{
		roleData := map[string]interface{}{
			"policies":       "a,b,c",
			"alias_metadata": metadata,
		}
		req := &logical.Request{
			Operation: logical.CreateOperation,
			Path:      "role/role1",
			Storage:   storage,
			Data:      roleData,
		}
		_ = b.requestNoErr(t, req)
	}

	// Assert that the role was created with the correct metadata
	{
		roleRoleIDReq := &logical.Request{
			Operation: logical.ReadOperation,
			Path:      "role/role1",
			Storage:   storage,
		}
		resp := b.requestNoErr(t, roleRoleIDReq)
		require.Equal(t, metadata, resp.Data["alias_metadata"])
	}

	// Get the role ID
	var roleID any
	{
		roleRoleIDReq := &logical.Request{
			Operation: logical.ReadOperation,
			Path:      "role/role1/role-id",
			Storage:   storage,
		}
		resp := b.requestNoErr(t, roleRoleIDReq)

		roleID = resp.Data["role_id"]
	}

	// Get the secret ID
	var secretID any
	{
		roleSecretIDReq := &logical.Request{
			Operation: logical.UpdateOperation,
			Path:      "role/role1/secret-id",
			Storage:   storage,
		}
		resp := b.requestNoErr(t, roleSecretIDReq)

		secretID = resp.Data["secret_id"]
	}

	// Login
	{
		loginData := map[string]interface{}{
			"role_id":   roleID,
			"secret_id": secretID,
		}
		loginReq := &logical.Request{
			Operation: logical.UpdateOperation,
			Path:      "login",
			Storage:   storage,
			Data:      loginData,
			Connection: &logical.Connection{
				RemoteAddr: "127.0.0.1",
			},
		}
		loginResp, err := b.HandleRequest(context.Background(), loginReq)
		require.NoError(t, err)
		require.False(t, loginResp.IsError())

		require.NotNil(t, loginResp.Auth, "expected a non-nil auth object in the response")

		require.Equal(t, metadata, loginResp.Auth.Alias.CustomMetadata)
	}
}
