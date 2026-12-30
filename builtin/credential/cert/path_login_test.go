// Copyright IBM Corp. 2016, 2026
// SPDX-License-Identifier: BUSL-1.1

package cert

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io/ioutil"
	"math/big"
	mathrand "math/rand"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/vault/helper/testhelpers/certhelpers"
	logicaltest "github.com/hashicorp/vault/helper/testhelpers/logical"
	"github.com/hashicorp/vault/sdk/helper/certutil"
	"github.com/hashicorp/vault/sdk/logical"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ocsp"
)

var ocspPort int

var source InMemorySource

type testLogger struct{}

func (t *testLogger) Log(args ...any) {
	fmt.Printf("%v", args)
}

func TestMain(m *testing.M) {
	source = make(InMemorySource)

	listener, err := net.Listen("tcp", ":0")
	if err != nil {
		return
	}

	ocspPort = listener.Addr().(*net.TCPAddr).Port
	srv := &http.Server{
		Addr:    "localhost:0",
		Handler: NewResponder(&testLogger{}, source, nil),
	}
	go func() {
		srv.Serve(listener)
	}()
	defer srv.Shutdown(context.Background())
	m.Run()
}

func TestCert_RoleResolve(t *testing.T) {
	certTemplate := &x509.Certificate{
		Subject: pkix.Name{
			CommonName: "example.com",
		},
		DNSNames:    []string{"example.com"},
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
		ExtKeyUsage: []x509.ExtKeyUsage{
			x509.ExtKeyUsageServerAuth,
			x509.ExtKeyUsageClientAuth,
		},
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment | x509.KeyUsageKeyAgreement,
		SerialNumber: big.NewInt(mathrand.Int63()),
		NotBefore:    time.Now().Add(-30 * time.Second),
		NotAfter:     time.Now().Add(262980 * time.Hour),
	}

	tempDir, connState, err := generateTestCertAndConnState(t, certTemplate, nil)
	if tempDir != "" {
		defer os.RemoveAll(tempDir)
	}
	if err != nil {
		t.Fatalf("error testing connection state: %v", err)
	}
	ca, err := ioutil.ReadFile(filepath.Join(tempDir, "ca_cert.pem"))
	if err != nil {
		t.Fatalf("err: %v", err)
	}

	logicaltest.Test(t, logicaltest.TestCase{
		CredentialBackend: testFactory(t),
		Steps: []logicaltest.TestStep{
			testAccStepCert(t, "web", ca, "foo", allowed{dns: "example.com"}, false),
			testAccStepLoginWithName(t, connState, "web"),
			testAccStepResolveRoleWithName(t, connState, "web"),
			// Test with caching disabled
			testAccStepSetRoleCacheSize(t, -1),
			testAccStepLoginWithName(t, connState, "web"),
			testAccStepResolveRoleWithName(t, connState, "web"),
		},
	})
}

func testAccStepResolveRoleWithName(t *testing.T, connState tls.ConnectionState, certName string) logicaltest.TestStep {
	return logicaltest.TestStep{
		Operation:       logical.ResolveRoleOperation,
		Path:            "login",
		Unauthenticated: true,
		ConnState:       &connState,
		Check: func(resp *logical.Response) error {
			if resp.Data["role"] != certName {
				t.Fatalf("Role was not as expected. Expected %s, received %s", certName, resp.Data["role"])
			}
			return nil
		},
		Data: map[string]interface{}{
			"name": certName,
		},
	}
}

func TestCert_RoleResolveWithoutProvidingCertName(t *testing.T) {
	certTemplate := &x509.Certificate{
		Subject: pkix.Name{
			CommonName: "example.com",
		},
		DNSNames:    []string{"example.com"},
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
		ExtKeyUsage: []x509.ExtKeyUsage{
			x509.ExtKeyUsageServerAuth,
			x509.ExtKeyUsageClientAuth,
		},
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment | x509.KeyUsageKeyAgreement,
		SerialNumber: big.NewInt(mathrand.Int63()),
		NotBefore:    time.Now().Add(-30 * time.Second),
		NotAfter:     time.Now().Add(262980 * time.Hour),
	}

	tempDir, connState, err := generateTestCertAndConnState(t, certTemplate, nil)
	if tempDir != "" {
		defer os.RemoveAll(tempDir)
	}
	if err != nil {
		t.Fatalf("error testing connection state: %v", err)
	}
	ca, err := ioutil.ReadFile(filepath.Join(tempDir, "ca_cert.pem"))
	if err != nil {
		t.Fatalf("err: %v", err)
	}

	logicaltest.Test(t, logicaltest.TestCase{
		CredentialBackend: testFactory(t),
		Steps: []logicaltest.TestStep{
			testAccStepCert(t, "web", ca, "foo", allowed{dns: "example.com"}, false),
			testAccStepLoginWithName(t, connState, "web"),
			testAccStepResolveRoleWithEmptyDataMap(t, connState, "web"),
			testAccStepSetRoleCacheSize(t, -1),
			testAccStepLoginWithName(t, connState, "web"),
			testAccStepResolveRoleWithEmptyDataMap(t, connState, "web"),
		},
	})
}

func testAccStepSetRoleCacheSize(t *testing.T, size int) logicaltest.TestStep {
	return logicaltest.TestStep{
		Operation: logical.UpdateOperation,
		Path:      "config",
		Data: map[string]interface{}{
			"role_cache_size": size,
		},
	}
}

func testAccStepResolveRoleWithEmptyDataMap(t *testing.T, connState tls.ConnectionState, certName string) logicaltest.TestStep {
	return logicaltest.TestStep{
		Operation:       logical.ResolveRoleOperation,
		Path:            "login",
		Unauthenticated: true,
		ConnState:       &connState,
		Check: func(resp *logical.Response) error {
			if resp.Data["role"] != certName {
				t.Fatalf("Role was not as expected. Expected %s, received %s", certName, resp.Data["role"])
			}
			return nil
		},
		Data: map[string]interface{}{},
	}
}

func testAccStepResolveRoleExpectRoleResolutionToFail(t *testing.T, connState tls.ConnectionState, certName string) logicaltest.TestStep {
	return logicaltest.TestStep{
		Operation:       logical.ResolveRoleOperation,
		Path:            "login",
		Unauthenticated: true,
		ConnState:       &connState,
		ErrorOk:         true,
		Check: func(resp *logical.Response) error {
			if resp == nil && !resp.IsError() {
				t.Fatalf("Response was not an error: resp:%#v", resp)
			}

			errString, ok := resp.Data["error"].(string)
			if !ok {
				t.Fatal("Error not part of response.")
			}

			if _, dataKeyExists := resp.Data["data"]; dataKeyExists {
				t.Fatal("metadata key 'data' existed in response without feature enabled")
			}

			if !strings.Contains(errString, certAuthFailMsg) {
				t.Fatalf("Error was not due to invalid role name. Error: %s", errString)
			}
			return nil
		},
		Data: map[string]interface{}{
			"name": certName,
		},
	}
}

func testAccStepResolveRoleExpectRoleResolutionToFailWithData(t *testing.T, connState tls.ConnectionState, certName string) logicaltest.TestStep {
	return logicaltest.TestStep{
		Operation:       logical.ResolveRoleOperation,
		Path:            "login",
		Unauthenticated: true,
		ConnState:       &connState,
		ErrorOk:         true,
		Check: func(resp *logical.Response) error {
			if resp == nil && !resp.IsError() {
				t.Fatalf("Response was not an error: resp:%#v", resp)
			}

			errString, ok := resp.Data["error"].(string)
			if !ok {
				t.Fatal("Error not part of response.")
			}

			dataKeysRaw, dataKeyExists := resp.Data["data"]
			if !dataKeyExists {
				t.Fatal("metadata key 'data' did not exist in response feature enabled")
			}
			dataKeys, ok := dataKeysRaw.(map[string]string)
			if !ok {
				t.Fatalf("the 'data' field was not a map: %T", dataKeysRaw)
			}

			for _, key := range []string{"common_name", "serial_number", "authority_key_id", "subject_key_id"} {
				require.Contains(t, dataKeys, key, "response metadata key %s was missing in response: %v", key, resp)
			}

			if !strings.Contains(errString, certAuthFailMsg) {
				t.Fatalf("Error was not due to invalid role name. Error: %s", errString)
			}
			return nil
		},
		Data: map[string]interface{}{
			"name": certName,
		},
	}
}

func testAccStepResolveRoleOCSPFail(t *testing.T, connState tls.ConnectionState, certName string) logicaltest.TestStep {
	return logicaltest.TestStep{
		Operation:       logical.ResolveRoleOperation,
		Path:            "login",
		Unauthenticated: true,
		ConnState:       &connState,
		ErrorOk:         true,
		Check: func(resp *logical.Response) error {
			if resp == nil || !resp.IsError() {
				t.Fatalf("Response was not an error: resp:%#v", resp)
			}

			errString, ok := resp.Data["error"].(string)
			if !ok {
				t.Fatal("Error not part of response.")
			}

			if !strings.Contains(errString, certAuthFailMsg) {
				t.Fatalf("Error was not due to OCSP failure. Error: %s", errString)
			}
			return nil
		},
		Data: map[string]interface{}{
			"name": certName,
		},
	}
}

func TestCert_RoleResolve_RoleDoesNotExist(t *testing.T) {
	certTemplate := &x509.Certificate{
		Subject: pkix.Name{
			CommonName: "example.com",
		},
		DNSNames:    []string{"example.com"},
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
		ExtKeyUsage: []x509.ExtKeyUsage{
			x509.ExtKeyUsageServerAuth,
			x509.ExtKeyUsageClientAuth,
		},
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment | x509.KeyUsageKeyAgreement,
		SerialNumber: big.NewInt(mathrand.Int63()),
		NotBefore:    time.Now().Add(-30 * time.Second),
		NotAfter:     time.Now().Add(262980 * time.Hour),
	}

	tempDir, connState, err := generateTestCertAndConnState(t, certTemplate, nil)
	if tempDir != "" {
		defer os.RemoveAll(tempDir)
	}
	if err != nil {
		t.Fatalf("error testing connection state: %v", err)
	}
	ca, err := ioutil.ReadFile(filepath.Join(tempDir, "ca_cert.pem"))
	if err != nil {
		t.Fatalf("err: %v", err)
	}

	logicaltest.Test(t, logicaltest.TestCase{
		CredentialBackend: testFactory(t),
		Steps: []logicaltest.TestStep{
			testAccStepCert(t, "web", ca, "foo", allowed{dns: "example.com"}, false),
			testAccStepLoginWithName(t, connState, "web"),
			testAccStepResolveRoleExpectRoleResolutionToFail(t, connState, "notweb"),
		},
	})
}

func TestCert_RoleResolveOCSP(t *testing.T) {
	certTemplate := &x509.Certificate{
		Subject: pkix.Name{
			CommonName: "example.com",
		},
		DNSNames:    []string{"example.com"},
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
		ExtKeyUsage: []x509.ExtKeyUsage{
			x509.ExtKeyUsageServerAuth,
			x509.ExtKeyUsageClientAuth,
		},
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment | x509.KeyUsageKeyAgreement,
		SerialNumber: big.NewInt(mathrand.Int63()),
		NotBefore:    time.Now().Add(-30 * time.Second),
		NotAfter:     time.Now().Add(262980 * time.Hour),
		OCSPServer:   []string{fmt.Sprintf("http://localhost:%d", ocspPort)},
	}
	tempDir, connState, err := generateTestCertAndConnState(t, certTemplate, nil)
	if tempDir != "" {
		defer os.RemoveAll(tempDir)
	}
	if err != nil {
		t.Fatalf("error testing connection state: %v", err)
	}
	ca, err := ioutil.ReadFile(filepath.Join(tempDir, "ca_cert.pem"))
	if err != nil {
		t.Fatalf("err: %v", err)
	}

	issuer := parsePEM(ca)
	pkf, err := ioutil.ReadFile(filepath.Join(tempDir, "ca_key.pem"))
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	pk, err := certutil.ParsePEMBundle(string(pkf))
	if err != nil {
		t.Fatalf("err: %v", err)
	}

	tempDir, connState2, err := generateTestCertAndConnState(t, certTemplate, nil)
	if err != nil {
		t.Fatalf("error testing connection state: %v", err)
	}
	ca2, err := ioutil.ReadFile(filepath.Join(tempDir, "ca_cert.pem"))
	if err != nil {
		t.Fatalf("err: %v", err)
	}

	issuer2 := parsePEM(ca2)
	pkf2, err := ioutil.ReadFile(filepath.Join(tempDir, "ca_key.pem"))
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	pk2, err := certutil.ParsePEMBundle(string(pkf2))
	if err != nil {
		t.Fatalf("err: %v", err)
	}

	type caData struct {
		privateKey crypto.Signer
		caBytes    []byte
		caChain    []*x509.Certificate
		connState  tls.ConnectionState
	}

	ca1Data := caData{
		pk.PrivateKey,
		ca,
		issuer,
		connState,
	}
	ca2Data := caData{
		pk2.PrivateKey,
		ca2,
		issuer2,
		connState2,
	}

	cases := []struct {
		name        string
		failOpen    bool
		certStatus  int
		errExpected bool
		caData      caData
		ocspCaCerts string
	}{
		{name: "failFalseGoodCert", certStatus: ocsp.Good, caData: ca1Data},
		{name: "failFalseRevokedCert", certStatus: ocsp.Revoked, errExpected: true, caData: ca1Data},
		{name: "failFalseUnknownCert", certStatus: ocsp.Unknown, errExpected: true, caData: ca1Data},
		{name: "failTrueGoodCert", failOpen: true, certStatus: ocsp.Good, caData: ca1Data},
		{name: "failTrueRevokedCert", failOpen: true, certStatus: ocsp.Revoked, errExpected: true, caData: ca1Data},
		{name: "failTrueUnknownCert", failOpen: true, certStatus: ocsp.Unknown, caData: ca1Data},
		{name: "failFalseGoodCertExtraCas", certStatus: ocsp.Good, caData: ca2Data, ocspCaCerts: string(pkf2)},
		{name: "failFalseRevokedCertExtraCas", certStatus: ocsp.Revoked, errExpected: true, caData: ca2Data, ocspCaCerts: string(pkf2)},
		{name: "failFalseUnknownCertExtraCas", certStatus: ocsp.Unknown, errExpected: true, caData: ca2Data, ocspCaCerts: string(pkf2)},
		{name: "failTrueGoodCertExtraCas", failOpen: true, certStatus: ocsp.Good, caData: ca2Data, ocspCaCerts: string(pkf2)},
		{name: "failTrueRevokedCertExtraCas", failOpen: true, certStatus: ocsp.Revoked, errExpected: true, caData: ca2Data, ocspCaCerts: string(pkf2)},
		{name: "failTrueUnknownCertExtraCas", failOpen: true, certStatus: ocsp.Unknown, caData: ca2Data, ocspCaCerts: string(pkf2)},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			resp, err := ocsp.CreateResponse(c.caData.caChain[0], c.caData.caChain[0], ocsp.Response{
				Status:       c.certStatus,
				SerialNumber: certTemplate.SerialNumber,
				ProducedAt:   time.Now(),
				ThisUpdate:   time.Now(),
				NextUpdate:   time.Now().Add(time.Hour),
			}, c.caData.privateKey)
			if err != nil {
				t.Fatal(err)
			}
			source[certTemplate.SerialNumber.String()] = resp

			b := testFactory(t)
			b.(*backend).ocspClient.ClearCache()
			var resolveStep logicaltest.TestStep
			var loginStep logicaltest.TestStep
			if c.errExpected {
				loginStep = testAccStepLoginWithNameInvalid(t, c.caData.connState, "web")
				resolveStep = testAccStepResolveRoleOCSPFail(t, c.caData.connState, "web")
			} else {
				loginStep = testAccStepLoginWithName(t, c.caData.connState, "web")
				resolveStep = testAccStepResolveRoleWithName(t, c.caData.connState, "web")
			}
			logicaltest.Test(t, logicaltest.TestCase{
				CredentialBackend: b,
				Steps: []logicaltest.TestStep{
					testAccStepCertWithExtraParams(t, "web", c.caData.caBytes, "foo", allowed{dns: "example.com"}, false,
						map[string]interface{}{"ocsp_enabled": true, "ocsp_fail_open": c.failOpen, "ocsp_ca_certificates": c.ocspCaCerts}),
					testAccStepReadCertPolicy(t, "web", false, map[string]interface{}{"ocsp_enabled": true, "ocsp_fail_open": c.failOpen, "ocsp_ca_certificates": c.ocspCaCerts}),
					loginStep,
					resolveStep,
				},
			})
		})
	}
}

// TestBackend_MatchesConstraintsUsesRoleOCSPFailMode verifies that an OCSP network failure is evaluated with the actual role's fail mode
// rather than a configuration merged from other roles
func TestBackend_MatchesConstraintsUsesRoleOCSPFailMode(t *testing.T) {
	t.Parallel()

	caTLS, leafTLS, _ := createCertAndKey(t)
	b := testFactory(t).(*backend)

	role := &ParsedCert{
		Entry: &CertEntry{
			OcspEnabled:         true,
			OcspFailOpen:        false,
			OcspServersOverride: []string{"http://127.0.0.1:1"},
			OcspMaxRetries:      0,
		},
		Certificates: []*x509.Certificate{caTLS.Leaf},
	}

	matches, err := b.matchesConstraints(
		context.Background(),
		leafTLS.Leaf,
		[]*x509.Certificate{leafTLS.Leaf, caTLS.Leaf},
		role,
	)

	require.Error(t, err)
	require.False(t, matches)
}

// TestCert_OcspCaCertificatesNotTrustedForLogin verifies that certificates in
// ocsp_ca_certificates are only used to verify OCSP responses and never act as
// trust anchors for login. A client issued by a CA that appears only in
// ocsp_ca_certificates must not authenticate against the role, with or without
// naming the role.
func TestCert_OcspCaCertificatesNotTrustedForLogin(t *testing.T) {
	t.Parallel()

	certTemplate := &x509.Certificate{
		Subject:      pkix.Name{CommonName: "example.com"},
		DNSNames:     []string{"example.com"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment | x509.KeyUsageKeyAgreement,
		SerialNumber: big.NewInt(mathrand.Int63()),
		NotBefore:    time.Now().Add(-30 * time.Second),
		NotAfter:     time.Now().Add(262980 * time.Hour),
	}

	tempDir, connState, err := generateTestCertAndConnState(t, certTemplate, nil)
	t.Cleanup(func() { os.RemoveAll(tempDir) })
	require.NoError(t, err)
	ca, err := os.ReadFile(filepath.Join(tempDir, "ca_cert.pem"))
	require.NoError(t, err)

	ocspTempDir, ocspConnState, err := generateTestCertAndConnState(t, certTemplate, nil)
	t.Cleanup(func() { os.RemoveAll(ocspTempDir) })
	require.NoError(t, err)
	ocspCA, err := os.ReadFile(filepath.Join(ocspTempDir, "ca_cert.pem"))
	require.NoError(t, err)

	logicaltest.Test(t, logicaltest.TestCase{
		CredentialBackend: testFactory(t),
		Steps: []logicaltest.TestStep{
			testAccStepCertWithExtraParams(t, "web", ca, "foo", allowed{dns: "example.com"}, false,
				map[string]interface{}{"ocsp_ca_certificates": string(ocspCA)}),
			testAccStepLoginWithName(t, connState, "web"),
			testAccStepLoginWithNameInvalid(t, ocspConnState, "web"),
			testAccStepLoginInvalid(t, ocspConnState),
		},
	})
}

// TestCert_OcspCaCertificatesPinnedLeaf verifies OCSP for a role pinning a
// non-CA leaf. The leaf's issuer is found by signature in ocsp_ca_certificates,
// whatever its position and even when the role's certificate bundles an
// unrelated certificate after the leaf. When no configured certificate issued
// the leaf, login is denied regardless of ocsp_fail_open, even if an unrelated
// CA serves a "good" response for the same serial number.
func TestCert_OcspCaCertificatesPinnedLeaf(t *testing.T) {
	// Not parallel: writes to the shared OCSP responder source.
	certTemplate := &x509.Certificate{
		Subject:      pkix.Name{CommonName: "example.com"},
		DNSNames:     []string{"example.com"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment | x509.KeyUsageKeyAgreement,
		SerialNumber: big.NewInt(mathrand.Int63()),
		NotBefore:    time.Now().Add(-30 * time.Second),
		NotAfter:     time.Now().Add(262980 * time.Hour),
		OCSPServer:   []string{fmt.Sprintf("http://localhost:%d", ocspPort)},
	}

	tempDir, connState, err := generateTestCertAndConnState(t, certTemplate, nil)
	t.Cleanup(func() { os.RemoveAll(tempDir) })
	require.NoError(t, err)
	leaf, err := os.ReadFile(filepath.Join(tempDir, "cert.pem"))
	require.NoError(t, err)
	ca, err := os.ReadFile(filepath.Join(tempDir, "ca_cert.pem"))
	require.NoError(t, err)
	caKeyPEM, err := os.ReadFile(filepath.Join(tempDir, "ca_key.pem"))
	require.NoError(t, err)
	caKey, err := certutil.ParsePEMBundle(string(caKeyPEM))
	require.NoError(t, err)

	unrelatedTempDir, _, err := generateTestCertAndConnState(t, certTemplate, nil)
	t.Cleanup(func() { os.RemoveAll(unrelatedTempDir) })
	require.NoError(t, err)
	unrelatedCA, err := os.ReadFile(filepath.Join(unrelatedTempDir, "ca_cert.pem"))
	require.NoError(t, err)
	unrelatedKeyPEM, err := os.ReadFile(filepath.Join(unrelatedTempDir, "ca_key.pem"))
	require.NoError(t, err)
	unrelatedKey, err := certutil.ParsePEMBundle(string(unrelatedKeyPEM))
	require.NoError(t, err)

	type responseSigner struct {
		cert *x509.Certificate
		key  crypto.Signer
	}
	issuerSigner := responseSigner{parsePEM(ca)[0], caKey.PrivateKey}
	unrelatedSigner := responseSigner{parsePEM(unrelatedCA)[0], unrelatedKey.PrivateKey}

	cases := []struct {
		name        string
		certificate string
		ocspCaCerts string
		signer      responseSigner
		certStatus  int
		failOpen    bool
		errExpected bool
	}{
		{name: "good", certificate: string(leaf), ocspCaCerts: string(unrelatedCA) + string(ca), signer: issuerSigner, certStatus: ocsp.Good},
		{name: "revoked", certificate: string(leaf), ocspCaCerts: string(unrelatedCA) + string(ca), signer: issuerSigner, certStatus: ocsp.Revoked, errExpected: true},
		{name: "bundledGood", certificate: string(leaf) + string(unrelatedCA), ocspCaCerts: string(ca), signer: issuerSigner, certStatus: ocsp.Good},
		{name: "bundledRevoked", certificate: string(leaf) + string(unrelatedCA), ocspCaCerts: string(ca), signer: issuerSigner, certStatus: ocsp.Revoked, errExpected: true},
		{name: "unrelatedIssuerFailClosed", certificate: string(leaf), ocspCaCerts: string(unrelatedCA), signer: unrelatedSigner, certStatus: ocsp.Good, errExpected: true},
		{name: "unrelatedIssuerFailOpen", certificate: string(leaf), ocspCaCerts: string(unrelatedCA), signer: unrelatedSigner, certStatus: ocsp.Good, failOpen: true, errExpected: true},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			resp, err := ocsp.CreateResponse(c.signer.cert, c.signer.cert, ocsp.Response{
				Status:       c.certStatus,
				SerialNumber: certTemplate.SerialNumber,
				ThisUpdate:   time.Now(),
				NextUpdate:   time.Now().Add(time.Hour),
			}, c.signer.key)
			require.NoError(t, err)
			source[certTemplate.SerialNumber.String()] = resp

			steps := []logicaltest.TestStep{
				testAccStepCertWithExtraParams(t, "web", []byte(c.certificate), "foo", allowed{dns: "example.com"}, false,
					map[string]interface{}{"ocsp_enabled": true, "ocsp_fail_open": c.failOpen, "ocsp_ca_certificates": c.ocspCaCerts}),
			}
			if c.errExpected {
				steps = append(steps, testAccStepLoginWithNameInvalid(t, connState, "web"), testAccStepLoginInvalid(t, connState))
			} else {
				steps = append(steps, testAccStepLoginWithName(t, connState, "web"))
			}

			logicaltest.Test(t, logicaltest.TestCase{
				CredentialBackend: testFactory(t),
				Steps:             steps,
			})
		})
	}
}

// TestCert_OcspCaCertificatesDelegatedResponder verifies that ocsp_ca_certificates
// still let a CA role accept OCSP responses signed by a delegated responder: a
// certificate issued by the role's CA with the OCSP Signing EKU. Without the
// responder in ocsp_ca_certificates, its responses must be rejected.
func TestCert_OcspCaCertificatesDelegatedResponder(t *testing.T) {
	t.Parallel()

	root := certhelpers.NewCert(t, certhelpers.CommonName("root.example.com"), certhelpers.IsCA(true), certhelpers.SelfSign())
	leaf := certhelpers.NewCert(t, certhelpers.CommonName("example.com"), certhelpers.DNS("example.com"), certhelpers.IP("127.0.0.1"), certhelpers.Parent(root))
	rootCert, err := x509.ParseCertificate(root.RawCert)
	require.NoError(t, err)

	responderKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	responderDER, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: big.NewInt(mathrand.Int63()),
		Subject:      pkix.Name{CommonName: "ocsp-responder.example.com"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageOCSPSigning},
	}, rootCert, &responderKey.PublicKey, root.PrivKey.PrivKey)
	require.NoError(t, err)
	responderCert, err := x509.ParseCertificate(responderDER)
	require.NoError(t, err)
	responderPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: responderDER})

	rootCAs := x509.NewCertPool()
	rootCAs.AddCert(rootCert)
	connState, err := testConnStateWithCert(leaf.TLSCert, rootCAs)
	require.NoError(t, err)

	cases := []struct {
		name        string
		certStatus  int
		ocspCaCerts string
		errExpected bool
	}{
		{name: "good", certStatus: ocsp.Good, ocspCaCerts: string(responderPEM)},
		{name: "revoked", certStatus: ocsp.Revoked, ocspCaCerts: string(responderPEM), errExpected: true},
		{name: "goodWithoutResponderConfigured", certStatus: ocsp.Good, errExpected: true},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			resp, err := ocsp.CreateResponse(rootCert, responderCert, ocsp.Response{
				Status:       c.certStatus,
				SerialNumber: leaf.Template.SerialNumber,
				ThisUpdate:   time.Now(),
				NextUpdate:   time.Now().Add(time.Hour),
			}, responderKey)
			require.NoError(t, err)
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write(resp)
			}))
			t.Cleanup(ts.Close)

			loginStep := testAccStepLoginWithName(t, connState, "web")
			if c.errExpected {
				loginStep = testAccStepLoginWithNameInvalid(t, connState, "web")
			}

			logicaltest.Test(t, logicaltest.TestCase{
				CredentialBackend: testFactory(t),
				Steps: []logicaltest.TestStep{
					testAccStepCertWithExtraParams(t, "web", root.Pem, "foo", allowed{dns: "example.com"}, false,
						map[string]interface{}{
							"ocsp_enabled":          true,
							"ocsp_servers_override": []string{ts.URL},
							"ocsp_ca_certificates":  c.ocspCaCerts,
						}),
					loginStep,
				},
			})
		})
	}
}

// TestCert_OcspCaCertificatesIntermediateNotTrustedForLogin verifies that an
// intermediate listed only in ocsp_ca_certificates is not a trust anchor. With
// the role trusting root R and intermediate I only in ocsp_ca_certificates, a
// client presenting just its leaf (issued by I) is denied, because the chain to
// R cannot be built. Presenting the leaf together with I still logs in.
func TestCert_OcspCaCertificatesIntermediateNotTrustedForLogin(t *testing.T) {
	t.Parallel()

	root := certhelpers.NewCert(t, certhelpers.CommonName("root.example.com"), certhelpers.IsCA(true), certhelpers.SelfSign())
	intermediate := certhelpers.NewCert(t, certhelpers.CommonName("intermediate.example.com"), certhelpers.IsCA(true), certhelpers.Parent(root))
	leaf := certhelpers.NewCert(t, certhelpers.CommonName("example.com"), certhelpers.DNS("example.com"), certhelpers.IP("127.0.0.1"), certhelpers.Parent(intermediate))

	rootCert, err := x509.ParseCertificate(root.RawCert)
	require.NoError(t, err)
	intermediateCert, err := x509.ParseCertificate(intermediate.RawCert)
	require.NoError(t, err)
	// Only used by the test TLS handshake, not by Vault.
	handshakeCAs := x509.NewCertPool()
	handshakeCAs.AddCert(rootCert)
	handshakeCAs.AddCert(intermediateCert)

	leafOnlyConnState, err := testConnStateWithCert(leaf.TLSCert, handshakeCAs)
	require.NoError(t, err)
	leafWithIntermediate := tls.Certificate{
		Certificate: [][]byte{leaf.RawCert, intermediate.RawCert},
		PrivateKey:  leaf.PrivKey.PrivKey,
	}
	chainConnState, err := testConnStateWithCert(leafWithIntermediate, handshakeCAs)
	require.NoError(t, err)

	logicaltest.Test(t, logicaltest.TestCase{
		CredentialBackend: testFactory(t),
		Steps: []logicaltest.TestStep{
			testAccStepCertWithExtraParams(t, "web", root.Pem, "foo", allowed{dns: "example.com"}, false,
				map[string]interface{}{"ocsp_ca_certificates": string(intermediate.Pem)}),
			testAccStepLoginWithNameInvalid(t, leafOnlyConnState, "web"),
			testAccStepLoginInvalid(t, leafOnlyConnState),
			testAccStepLoginWithName(t, chainConnState, "web"),
		},
	})
}

// TestCert_MetadataOnFailure verifies that we return the cert metadata
// in the response on failures if the configuration option is enabled.
func TestCert_MetadataOnFailure(t *testing.T) {
	certTemplate := &x509.Certificate{
		Subject: pkix.Name{
			CommonName: "example.com",
		},
		DNSNames:    []string{"example.com"},
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
		ExtKeyUsage: []x509.ExtKeyUsage{
			x509.ExtKeyUsageServerAuth,
			x509.ExtKeyUsageClientAuth,
		},
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment | x509.KeyUsageKeyAgreement,
		SerialNumber: big.NewInt(mathrand.Int63()),
		NotBefore:    time.Now().Add(-30 * time.Second),
		NotAfter:     time.Now().Add(262980 * time.Hour),
	}

	tempDir, connState, err := generateTestCertAndConnState(t, certTemplate, nil)
	if tempDir != "" {
		defer os.RemoveAll(tempDir)
	}
	if err != nil {
		t.Fatalf("error testing connection state: %v", err)
	}
	ca, err := ioutil.ReadFile(filepath.Join(tempDir, "ca_cert.pem"))
	if err != nil {
		t.Fatalf("err: %v", err)
	}

	logicaltest.Test(t, logicaltest.TestCase{
		CredentialBackend: testFactory(t),
		Steps: []logicaltest.TestStep{
			testStepEnableMetadataFailures(),
			testAccStepCert(t, "web", ca, "foo", allowed{dns: "example.com"}, false),
			testAccStepLoginWithName(t, connState, "web"),
			testAccStepResolveRoleExpectRoleResolutionToFailWithData(t, connState, "notweb"),
		},
	})
}

// TestCert_OCSPIntermediateDirectSigning verifies that when an OCSP response
// is directly signed by an intermediate CA (and embeds the intermediate CA's
// certificate in the response), client authentication succeeds over OCSP.
func TestCert_OCSPIntermediateDirectSigning(t *testing.T) {
	t.Parallel()

	root := certhelpers.NewCert(t, certhelpers.CommonName("root.example.com"), certhelpers.IsCA(true), certhelpers.SelfSign())
	intermediate := certhelpers.NewCert(t, certhelpers.CommonName("intermediate.example.com"), certhelpers.IsCA(true), certhelpers.Parent(root))
	leaf := certhelpers.NewCert(t, certhelpers.CommonName("example.com"), certhelpers.DNS("example.com"), certhelpers.IP("127.0.0.1"), certhelpers.Parent(intermediate))

	rootCert, err := x509.ParseCertificate(root.RawCert)
	require.NoError(t, err)
	intermediateCert, err := x509.ParseCertificate(intermediate.RawCert)
	require.NoError(t, err)

	handshakeCAs := x509.NewCertPool()
	handshakeCAs.AddCert(rootCert)
	handshakeCAs.AddCert(intermediateCert)

	leafWithIntermediate := tls.Certificate{
		Certificate: [][]byte{leaf.RawCert, intermediate.RawCert},
		PrivateKey:  leaf.PrivKey.PrivKey,
	}
	connState, err := testConnStateWithCert(leafWithIntermediate, handshakeCAs)
	require.NoError(t, err)

	cases := []struct {
		name        string
		certStatus  int
		errExpected bool
	}{
		{name: "good", certStatus: ocsp.Good, errExpected: false},
		{name: "revoked", certStatus: ocsp.Revoked, errExpected: true},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			// Intermediate CA signs the response directly and embeds its certificate
			resp, err := ocsp.CreateResponse(intermediateCert, intermediateCert, ocsp.Response{
				Certificate:  intermediateCert,
				Status:       c.certStatus,
				SerialNumber: leaf.Template.SerialNumber,
				ThisUpdate:   time.Now().Add(-time.Hour),
				NextUpdate:   time.Now().Add(time.Hour),
			}, intermediate.PrivKey.PrivKey)
			require.NoError(t, err)

			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write(resp)
			}))
			t.Cleanup(ts.Close)

			loginStep := testAccStepLoginWithName(t, connState, "web")
			if c.errExpected {
				loginStep = testAccStepLoginWithNameInvalid(t, connState, "web")
			}

			logicaltest.Test(t, logicaltest.TestCase{
				CredentialBackend: testFactory(t),
				Steps: []logicaltest.TestStep{
					testAccStepCertWithExtraParams(t, "web", root.Pem, "foo", allowed{dns: "example.com"}, false,
						map[string]interface{}{
							"ocsp_enabled":          true,
							"ocsp_fail_open":        false,
							"ocsp_servers_override": []string{ts.URL},
						}),
					loginStep,
				},
			})
		})
	}
}
