// Copyright IBM Corp. 2016, 2026
// SPDX-License-Identifier: BUSL-1.1

package ssh

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"net"
	"testing"
	"time"

	"github.com/hashicorp/vault/sdk/logical"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"
)

// newMLDSATestBackend returns an SSH backend with in-memory storage.
func newMLDSATestBackend(t *testing.T) (logical.Backend, logical.Storage) {
	t.Helper()

	config := logical.TestBackendConfig()
	config.StorageView = &logical.InmemStorage{}
	b, err := Factory(context.Background(), config)
	require.NoError(t, err)
	return b, config.StorageView
}

func mldsaRequest(t *testing.T, b logical.Backend, s logical.Storage, op logical.Operation, path string, data map[string]interface{}) *logical.Response {
	t.Helper()

	resp, err := b.HandleRequest(context.Background(), &logical.Request{
		Operation: op,
		Path:      path,
		Storage:   s,
		Data:      data,
	})
	require.NoError(t, err)
	return resp
}

func newMLDSAUserKey(t *testing.T) (ssh.PublicKey, string) {
	t.Helper()

	priv, err := ssh.GenerateCompositeKey(ssh.KeyAlgoMLDSA44Ed25519)
	require.NoError(t, err)
	pub, err := ssh.NewPublicKey(priv.Public())
	require.NoError(t, err)
	return pub, string(ssh.MarshalAuthorizedKey(pub))
}

func newEd25519UserKey(t *testing.T) string {
	t.Helper()

	pub, _, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	sshPub, err := ssh.NewPublicKey(pub)
	require.NoError(t, err)
	return string(ssh.MarshalAuthorizedKey(sshPub))
}

// requireCertFromCA parses a signed key and checks that it is a valid user
// certificate for principal, signed by the CA public key caPublicKey.
func requireCertFromCA(t *testing.T, signedKey, caPublicKey, principal string) *ssh.Certificate {
	t.Helper()

	ca, _, _, _, err := ssh.ParseAuthorizedKey([]byte(caPublicKey))
	require.NoError(t, err)
	parsed, _, _, _, err := ssh.ParseAuthorizedKey([]byte(signedKey))
	require.NoError(t, err)
	cert, ok := parsed.(*ssh.Certificate)
	require.True(t, ok, "signed_key is not a certificate: %T", parsed)

	checker := ssh.CertChecker{
		IsUserAuthority: func(auth ssh.PublicKey) bool {
			return string(auth.Marshal()) == string(ca.Marshal())
		},
	}
	_, err = checker.Authenticate(fakeConnMetadata{user: principal}, cert)
	require.NoError(t, err)
	return cert
}

type fakeConnMetadata struct {
	ssh.ConnMetadata
	user string
}

func (m fakeConnMetadata) User() string          { return m.user }
func (m fakeConnMetadata) RemoteAddr() net.Addr  { return &net.TCPAddr{} }
func (m fakeConnMetadata) SessionID() []byte     { return nil }
func (m fakeConnMetadata) ClientVersion() []byte { return nil }

// TestSSH_MLDSA44Ed25519CA checks that a generated ssh-mldsa44-ed25519 CA
// signs both classical and post-quantum user keys, and that the resulting
// certificates carry a composite signature that verifies against the CA.
func TestSSH_MLDSA44Ed25519CA(t *testing.T) {
	b, s := newMLDSATestBackend(t)

	resp := mldsaRequest(t, b, s, logical.UpdateOperation, "config/ca", map[string]interface{}{
		"generate_signing_key": true,
		"key_type":             ssh.KeyAlgoMLDSA44Ed25519,
	})
	require.False(t, resp.IsError(), "config/ca: %v", resp.Error())
	caPublicKey := resp.Data["public_key"].(string)
	ca, _, _, _, err := ssh.ParseAuthorizedKey([]byte(caPublicKey))
	require.NoError(t, err)
	require.Equal(t, ssh.KeyAlgoMLDSA44Ed25519, ca.Type())

	resp = mldsaRequest(t, b, s, logical.UpdateOperation, "roles/pq", map[string]interface{}{
		"key_type":                "ca",
		"allow_user_certificates": true,
		"allowed_users":           "alice",
		"ttl":                     "30m",
	})
	require.Nil(t, resp)

	userKey, userAuthorizedKey := newMLDSAUserKey(t)
	for name, publicKey := range map[string]string{
		"mldsa44-ed25519 user key": userAuthorizedKey,
		"ed25519 user key":         newEd25519UserKey(t),
	} {
		t.Run(name, func(t *testing.T) {
			resp := mldsaRequest(t, b, s, logical.UpdateOperation, "sign/pq", map[string]interface{}{
				"public_key":       publicKey,
				"valid_principals": "alice",
			})
			require.False(t, resp.IsError(), "sign: %v", resp.Error())

			cert := requireCertFromCA(t, resp.Data["signed_key"].(string), caPublicKey, "alice")
			require.Equal(t, ssh.KeyAlgoMLDSA44Ed25519, cert.Signature.Format)
			require.Equal(t, ssh.KeyAlgoMLDSA44Ed25519, cert.SignatureKey.Type())
		})
	}

	// A post-quantum user key in a certificate uses the OpenSSH 10.6
	// certificate type.
	resp = mldsaRequest(t, b, s, logical.UpdateOperation, "sign/pq", map[string]interface{}{
		"public_key":       userAuthorizedKey,
		"valid_principals": "alice",
	})
	require.False(t, resp.IsError(), "sign: %v", resp.Error())
	cert := requireCertFromCA(t, resp.Data["signed_key"].(string), caPublicKey, "alice")
	require.Equal(t, ssh.CertAlgoMLDSA44Ed25519, cert.Type())
	require.Equal(t, userKey.Marshal(), cert.Key.Marshal())
}

// TestSSH_MLDSA44Ed25519ImportedCA checks that an externally generated
// ssh-mldsa44-ed25519 key pair can be imported as the CA.
func TestSSH_MLDSA44Ed25519ImportedCA(t *testing.T) {
	b, s := newMLDSATestBackend(t)

	priv, err := ssh.GenerateCompositeKey(ssh.KeyAlgoMLDSA44Ed25519)
	require.NoError(t, err)
	block, err := ssh.MarshalPrivateKey(priv, "")
	require.NoError(t, err)
	pub, err := ssh.NewPublicKey(priv.Public())
	require.NoError(t, err)
	caPublicKey := string(ssh.MarshalAuthorizedKey(pub))

	resp := mldsaRequest(t, b, s, logical.UpdateOperation, "config/ca", map[string]interface{}{
		"generate_signing_key": false,
		"public_key":           caPublicKey,
		"private_key":          string(pem.EncodeToMemory(block)),
	})
	require.False(t, resp != nil && resp.IsError(), "config/ca: %v", resp.Error())

	resp = mldsaRequest(t, b, s, logical.ReadOperation, "config/ca", nil)
	require.Equal(t, caPublicKey, resp.Data["public_key"])

	resp = mldsaRequest(t, b, s, logical.UpdateOperation, "roles/pq", map[string]interface{}{
		"key_type":                "ca",
		"allow_user_certificates": true,
		"allowed_users":           "alice",
	})
	require.Nil(t, resp)

	_, userAuthorizedKey := newMLDSAUserKey(t)
	resp = mldsaRequest(t, b, s, logical.UpdateOperation, "sign/pq", map[string]interface{}{
		"public_key":       userAuthorizedKey,
		"valid_principals": "alice",
	})
	require.False(t, resp.IsError(), "sign: %v", resp.Error())
	requireCertFromCA(t, resp.Data["signed_key"].(string), caPublicKey, "alice")
}

// TestSSH_MLDSA44Ed25519AllowedUserKeyLengths checks that roles can allow or
// restrict ssh-mldsa44-ed25519 user keys through allowed_user_key_lengths.
func TestSSH_MLDSA44Ed25519AllowedUserKeyLengths(t *testing.T) {
	b, s := newMLDSATestBackend(t)

	resp := mldsaRequest(t, b, s, logical.UpdateOperation, "config/ca", map[string]interface{}{
		"generate_signing_key": true,
		"key_type":             "ed25519",
	})
	require.False(t, resp.IsError(), "config/ca: %v", resp.Error())

	_, mldsaKey := newMLDSAUserKey(t)
	ed25519Key := newEd25519UserKey(t)

	cases := []struct {
		name      string
		allowed   map[string]interface{}
		mldsaOK   bool
		ed25519OK bool
	}{
		{"short name", map[string]interface{}{"mldsa44-ed25519": []int{0}}, true, false},
		{"algorithm name", map[string]interface{}{ssh.KeyAlgoMLDSA44Ed25519: []int{0}}, true, false},
		{"both", map[string]interface{}{"mldsa44-ed25519": []int{0}, "ed25519": []int{0}}, true, true},
		{"ed25519 only", map[string]interface{}{"ed25519": []int{0}}, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := mldsaRequest(t, b, s, logical.UpdateOperation, "roles/restricted", map[string]interface{}{
				"key_type":                 "ca",
				"allow_user_certificates":  true,
				"allowed_users":            "alice",
				"allowed_user_key_lengths": tc.allowed,
			})
			require.Nil(t, resp)

			for key, ok := range map[string]bool{mldsaKey: tc.mldsaOK, ed25519Key: tc.ed25519OK} {
				resp := mldsaRequest(t, b, s, logical.UpdateOperation, "sign/restricted", map[string]interface{}{
					"public_key":       key,
					"valid_principals": "alice",
				})
				require.Equal(t, !ok, resp.IsError(), "key %.30s: %v", key, resp.Error())
			}
		})
	}
}

// TestSSH_MLDSA44Ed25519Issue checks that the issue endpoint can generate an
// ssh-mldsa44-ed25519 user key pair and certificate.
func TestSSH_MLDSA44Ed25519Issue(t *testing.T) {
	b, s := newMLDSATestBackend(t)

	resp := mldsaRequest(t, b, s, logical.UpdateOperation, "config/ca", map[string]interface{}{
		"generate_signing_key": true,
		"key_type":             "mldsa44-ed25519",
	})
	require.False(t, resp.IsError(), "config/ca: %v", resp.Error())
	caPublicKey := resp.Data["public_key"].(string)

	resp = mldsaRequest(t, b, s, logical.UpdateOperation, "roles/pq", map[string]interface{}{
		"key_type":                 "ca",
		"allow_user_certificates":  true,
		"allowed_users":            "alice",
		"allowed_user_key_lengths": map[string]interface{}{"mldsa44-ed25519": []int{0}},
	})
	require.Nil(t, resp)

	resp = mldsaRequest(t, b, s, logical.UpdateOperation, "issue/pq", map[string]interface{}{
		"key_type":         "mldsa44-ed25519",
		"valid_principals": "alice",
		"ttl":              time.Hour.String(),
	})
	require.False(t, resp.IsError(), "issue: %v", resp.Error())
	require.Equal(t, "mldsa44-ed25519", resp.Data["private_key_type"])

	signer, err := ssh.ParsePrivateKey([]byte(resp.Data["private_key"].(string)))
	require.NoError(t, err)
	require.Equal(t, ssh.KeyAlgoMLDSA44Ed25519, signer.PublicKey().Type())

	cert := requireCertFromCA(t, resp.Data["signed_key"].(string), caPublicKey, "alice")
	require.Equal(t, signer.PublicKey().Marshal(), cert.Key.Marshal())
}
