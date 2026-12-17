// Copyright IBM Corp. 2016, 2025
// SPDX-License-Identifier: BUSL-1.1

package command

import (
	"bytes"
	"crypto/x509"
	"encoding/pem"
	"strings"
	"testing"

	"github.com/hashicorp/vault/api"
	base "github.com/hashicorp/vault/command/base"
	"github.com/hashicorp/vault/sdk/helper/certutil"
	"github.com/stretchr/testify/require"
)

// TestPKIReIssueIntermediate tests that the pki reissue command line tool accurately copies information from the
// template certificate to the newly issued certificate, by issuing and reissuing several certificates and seeing how
// they related to each other.
func TestPKIReIssueIntermediate(t *testing.T) {
	t.Parallel()

	client, closer := testVaultServer(t)
	defer closer()

	// Relationship Map to Create
	//          pki-root			| pki-newroot | pki-empty
	// RootX1    RootX2    RootX4     RootX3
	//   |								 |
	// ----------------------------------------------
	//   v								 v
	// IntX1					  	   IntX2       pki-int
	//   |								 |
	//   v								 v
	// IntX3 (-----------------------) IntX3
	//
	// Here X1,X2 have the same name (same mount)
	// RootX4 uses the same key as RootX1 (but a different common_name/subject)
	// RootX3 has the same name, and is on a different mount
	// RootX1 has issued IntX1; RootX3 has issued IntX2
	createComplicatedIssuerSetUpWithReIssueIntermediate(t, client)

	runPkiVerifySignTests(t, client)

	runPkiListIntermediateTests(t, client)
}

func createComplicatedIssuerSetUpWithReIssueIntermediate(t *testing.T, client *api.Client) {
	// Relationship Map to Create
	//          pki-root			| pki-newroot  | pki-empty
	// RootX1    RootX2    RootX4     RootX3
	//   |								 |
	// ----------------------------------------------
	//   v								 v
	// IntX1					  	   IntX2       pki-int
	//   |								 |
	//   v								 v
	// IntX3 (-----------------------) IntX3
	//
	// Here X1,X2 have the same name (same mount)
	// RootX4 uses the same key as RootX1 (but a different common_name/subject)
	// RootX3 has the same name, and is on a different mount
	// RootX1 has issued IntX1; RootX3 has issued IntX2

	if err := client.Sys().Mount("pki-root", &api.MountInput{
		Type: "pki",
		Config: api.MountConfigInput{
			MaxLeaseTTL: "36500d",
		},
	}); err != nil {
		t.Fatalf("pki mount error: %#v", err)
	}

	if err := client.Sys().Mount("pki-newroot", &api.MountInput{
		Type: "pki",
		Config: api.MountConfigInput{
			MaxLeaseTTL: "36500d",
		},
	}); err != nil {
		t.Fatalf("pki mount error: %#v", err)
	}

	if err := client.Sys().Mount("pki-int", &api.MountInput{
		Type: "pki",
		Config: api.MountConfigInput{
			MaxLeaseTTL: "36500d",
		},
	}); err != nil {
		t.Fatalf("pki mount error: %#v", err)
	}

	// Used to check handling empty list responses: Not Used for Any Issuers / Certificates
	if err := client.Sys().Mount("pki-empty", &api.MountInput{
		Type:   "pki",
		Config: api.MountConfigInput{},
	}); err != nil {
		t.Fatalf("pki mount error: %#v", err)
	}

	resp, err := client.Logical().Write("pki-root/root/generate/internal", map[string]interface{}{
		"key_type":    "ec",
		"common_name": "Root X",
		"ttl":         "3650d",
		"issuer_name": "rootX1",
		"key_name":    "rootX1",
	})
	if err != nil || resp == nil {
		t.Fatalf("failed to prime CA: %v", err)
	}

	resp, err = client.Logical().Write("pki-root/root/generate/internal", map[string]interface{}{
		"key_type":    "ec",
		"common_name": "Root X",
		"ttl":         "3650d",
		"issuer_name": "rootX2",
	})
	if err != nil || resp == nil {
		t.Fatalf("failed to prime CA: %v", err)
	}

	if resp, err := client.Logical().Write("pki-newroot/root/generate/internal", map[string]interface{}{
		"key_type":    "ec",
		"common_name": "Root X",
		"ttl":         "3650d",
		"issuer_name": "rootX3",
	}); err != nil || resp == nil {
		t.Fatalf("failed to prime CA: %v", err)
	}

	if resp, err := client.Logical().Write("pki-root/root/generate/existing", map[string]interface{}{
		"common_name": "Root X4",
		"ttl":         "3650d",
		"issuer_name": "rootX4",
		"key_ref":     "rootX1",
	}); err != nil || resp == nil {
		t.Fatalf("failed to prime CA: %v", err)
	}

	stdout := bytes.NewBuffer(nil)
	stderr := bytes.NewBuffer(nil)
	runOpts := &base.RunOptions{
		Stdout: stdout,
		Stderr: stderr,
		Client: client,
	}

	// Intermediate X1
	intX1CallArgs := []string{
		"pki", "issue", "-format=json", "-issuer_name=intX1",
		"pki-root/issuer/rootX1",
		"pki-int/",
		"key_type=rsa",
		"common_name=Int X1",
		"ou=thing",
		"ttl=3650d",
	}
	codeOut := RunCustom(intX1CallArgs, runOpts)
	if codeOut != 0 {
		t.Fatalf("error issuing intermediate X1, code: %d \n stdout: %v \n stderr: %v", codeOut, stdout, stderr)
	}

	// Intermediate X2 - using ReIssue
	intX2CallArgs := []string{
		"pki", "reissue", "-format=json", "-issuer_name=intX2",
		"pki-newroot/issuer/rootX3",
		"pki-int/issuer/intX1",
		"pki-int/",
		"key_type=ec",
		"common_name=Int X2",
	}
	codeOut = RunCustom(intX2CallArgs, runOpts)
	if codeOut != 0 {
		t.Fatalf("error issuing intermediate X2, code: %d \n stdout: %v \n stderr: %v", codeOut, stdout, stderr)
	}

	// Intermediate X3
	intX3OriginalCallArgs := []string{
		"pki", "issue", "-format=json", "-issuer_name=intX3",
		"pki-int/issuer/intX1",
		"pki-int/",
		"key_type=ec",
		"use_pss=true", // This is meaningful because rootX1 is an RSA key
		"signature_bits=512",
		"common_name=Int X3",
		"ttl=3650d",
	}
	codeOut = RunCustom(intX3OriginalCallArgs, runOpts)
	if codeOut != 0 {
		t.Fatalf("error issuing intermediate X3, code: %d \n stdout: %v \n stderr: %v", codeOut, stdout, stderr)
	}

	intX3AdaptedCallArgs := []string{
		"pki", "reissue", "-format=json", "-issuer_name=intX3also", "-type=existing",
		"pki-int/issuer/intX2", // This is a EC key
		"pki-int/issuer/intX3", // This template includes use_pss = true which can't be accomodated
		"pki-int/",
	}
	codeOut = RunCustom(intX3AdaptedCallArgs, runOpts)
	if codeOut != 0 {
		t.Fatalf("error issuing intermediate X3also, code: %d \n stdout: %v \n stderr: %v", codeOut, stdout, stderr)
	}
}

// TestPKIReIssueIntermediate_Stdin verifies that pki reissue reads K=V data
// given as "-" from the stdin in RunOptions rather than the process's stdin:
// the reissued intermediate's common name only appears in that input.
func TestPKIReIssueIntermediate_Stdin(t *testing.T) {
	t.Parallel()

	client, closer := testVaultServer(t)
	defer closer()

	for _, mount := range []string{"pki-root", "pki-int"} {
		require.NoError(t, client.Sys().Mount(mount, &api.MountInput{
			Type:   "pki",
			Config: api.MountConfigInput{MaxLeaseTTL: "87600h"},
		}))
	}
	_, err := client.Logical().Write("pki-root/root/generate/internal", map[string]interface{}{
		"key_type":    "ec",
		"common_name": "Root",
		"issuer_name": "root",
		"ttl":         "87600h",
	})
	require.NoError(t, err)

	stdout := bytes.NewBuffer(nil)
	stderr := bytes.NewBuffer(nil)
	code := RunCustom([]string{
		"pki", "issue", "-format=json", "-issuer_name=template",
		"pki-root/issuer/root",
		"pki-int/",
		"key_type=ec",
		"common_name=Template",
		"ttl=8760h",
	}, &base.RunOptions{Stdout: stdout, Stderr: stderr, Client: client})
	require.Equal(t, 0, code, "stdout: %s\nstderr: %s", stdout, stderr)

	code = RunCustom([]string{
		"pki", "reissue", "-format=json", "-issuer_name=reissued",
		"pki-root/issuer/root",
		"pki-int/issuer/template",
		"pki-int/",
		"-",
	}, &base.RunOptions{
		Stdin:  strings.NewReader(`{"common_name": "Reissued From Stdin"}`),
		Stdout: stdout,
		Stderr: stderr,
		Client: client,
	})
	require.Equal(t, 0, code, "stdout: %s\nstderr: %s", stdout, stderr)

	resp, err := client.Logical().Read("pki-int/issuer/reissued")
	require.NoError(t, err)
	require.NotNil(t, resp)
	certPEM, ok := resp.Data["certificate"].(string)
	require.True(t, ok)
	block, _ := pem.Decode([]byte(certPEM))
	require.NotNil(t, block)
	cert, err := x509.ParseCertificate(block.Bytes)
	require.NoError(t, err)
	require.Equal(t, "Reissued From Stdin", cert.Subject.CommonName)
}

// TestPKIReIssueIntermediate_ParameterSet verifies that pki reissue gives the
// new issuer the same ML-DSA parameter set as the template issuer, unless the
// user asks for a different one, and that other key types are unaffected.
// Previously the new issuer was always ml-dsa-44, because the template built
// from the source certificate never carried a parameter_set and the API
// defaults a missing one to ml-dsa-44.
func TestPKIReIssueIntermediate_ParameterSet(t *testing.T) {
	t.Parallel()

	client, closer := testVaultServer(t)
	t.Cleanup(closer)

	tests := []struct {
		name             string
		keyType          string
		parameterSet     string   // parameter set of the template issuer, empty for key types without one
		extraArgs        []string // K=V arguments given to pki reissue
		wantAlgorithm    x509.PublicKeyAlgorithm
		wantParameterSet certutil.ParameterSet
	}{
		{
			name:             "ml-dsa-44",
			keyType:          "ml-dsa",
			parameterSet:     certutil.MLDSA44,
			wantAlgorithm:    x509.MLDSA,
			wantParameterSet: certutil.MLDSA44,
		},
		{
			name:             "ml-dsa-65",
			keyType:          "ml-dsa",
			parameterSet:     certutil.MLDSA65,
			wantAlgorithm:    x509.MLDSA,
			wantParameterSet: certutil.MLDSA65,
		},
		{
			name:             "ml-dsa-87",
			keyType:          "ml-dsa",
			parameterSet:     certutil.MLDSA87,
			wantAlgorithm:    x509.MLDSA,
			wantParameterSet: certutil.MLDSA87,
		},
		{
			name:             "ml-dsa-65-overridden-to-87",
			keyType:          "ml-dsa",
			parameterSet:     certutil.MLDSA65,
			extraArgs:        []string{"parameter_set=" + certutil.MLDSA87},
			wantAlgorithm:    x509.MLDSA,
			wantParameterSet: certutil.MLDSA87,
		},
		{
			name:          "ec",
			keyType:       "ec",
			wantAlgorithm: x509.ECDSA,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			mount := "pki-" + tt.name
			require.NoError(t, client.Sys().Mount(mount, &api.MountInput{
				Type:   "pki",
				Config: api.MountConfigInput{MaxLeaseTTL: "87600h"},
			}))

			rootData := map[string]interface{}{
				"common_name": "Root",
				"key_type":    tt.keyType,
				"issuer_name": "template",
				"ttl":         "87600h",
			}
			if tt.parameterSet != "" {
				rootData["parameter_set"] = tt.parameterSet
			}
			_, err := client.Logical().Write(mount+"/root/generate/internal", rootData)
			require.NoError(t, err)

			stdout := bytes.NewBuffer(nil)
			stderr := bytes.NewBuffer(nil)
			args := []string{
				"pki", "reissue", "-format=json", "-issuer_name=reissued",
				mount + "/issuer/template", // parent
				mount + "/issuer/template", // template
				mount + "/",
			}
			code := RunCustom(append(args, tt.extraArgs...), &base.RunOptions{Stdout: stdout, Stderr: stderr, Client: client})
			require.Equal(t, 0, code, "stdout: %s\nstderr: %s", stdout, stderr)

			resp, err := client.Logical().Read(mount + "/issuer/reissued")
			require.NoError(t, err)
			require.NotNil(t, resp)
			certPEM, ok := resp.Data["certificate"].(string)
			require.True(t, ok)
			block, _ := pem.Decode([]byte(certPEM))
			require.NotNil(t, block)
			cert, err := x509.ParseCertificate(block.Bytes)
			require.NoError(t, err)

			require.Equal(t, tt.wantAlgorithm, cert.PublicKeyAlgorithm, "key algorithm of the reissued issuer")
			require.Equal(t, tt.wantParameterSet, certutil.GetMLDSAParameterSet(cert.PublicKey), "parameter set of the reissued issuer")
		})
	}
}
