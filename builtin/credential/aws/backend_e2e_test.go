// Copyright IBM Corp. 2016, 2025
// SPDX-License-Identifier: BUSL-1.1

package awsauth

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/vault/api"
	vaulthttp "github.com/hashicorp/vault/http"
	"github.com/hashicorp/vault/sdk/logical"
	"github.com/hashicorp/vault/vault"
)

func TestBackend_E2E_Initialize(t *testing.T) {
	ctx := context.Background()

	// Set up the cluster.  This will trigger an Initialize(); we sleep briefly
	// awaiting its completion.
	cluster := setupAwsTestCluster(t, ctx)
	time.Sleep(time.Second)
	core := cluster.Cores[0]

	// Fetch the aws auth's path in storage.  This is a uuid that is different
	// every time we run the test
	authUuids, err := core.UnderlyingStorage.List(ctx, "auth/")
	if err != nil {
		t.Fatal(err)
	}
	if len(authUuids) != 1 {
		t.Fatalf("expected exactly one auth path")
	}
	awsPath := "auth/" + authUuids[0]

	// Make sure that the upgrade happened, by fishing the 'config/version'
	// entry out of storage.  We can't use core.Client.Logical().Read() to do
	// this, because 'config/version' hasn't been exposed as a path.
	version, err := core.UnderlyingStorage.Get(ctx, awsPath+"config/version")
	if err != nil {
		t.Fatal(err)
	}
	if version == nil {
		t.Fatalf("no config found")
	}

	// Nuke the version, so we can pretend that Initialize() has never been run
	if err := core.UnderlyingStorage.Delete(ctx, awsPath+"config/version"); err != nil {
		t.Fatal(err)
	}
	version, err = core.UnderlyingStorage.Get(ctx, awsPath+"config/version")
	if err != nil {
		t.Fatal(err)
	}
	if version != nil {
		t.Fatalf("version found")
	}

	// Create a role
	data := map[string]interface{}{
		"auth_type":       "ec2",
		"policies":        "default",
		"bound_subnet_id": "subnet-abcdef",
	}
	if _, err := core.Client.Logical().Write("auth/aws/role/test-role", data); err != nil {
		t.Fatal(err)
	}
	role, err := core.Client.Logical().Read("auth/aws/role/test-role")
	if err != nil {
		t.Fatal(err)
	}
	if role == nil {
		t.Fatalf("no role found")
	}

	// There should _still_ be no config version
	version, err = core.UnderlyingStorage.Get(ctx, awsPath+"config/version")
	if err != nil {
		t.Fatal(err)
	}
	if version != nil {
		t.Fatalf("version found")
	}

	// Seal, and then Unseal. This will once again trigger an Initialize(),
	// only this time there will be a role present during the upgrade.
	core.Seal(t)
	cluster.UnsealCores(t)
	time.Sleep(time.Second)

	// Now the config version should be there again
	version, err = core.UnderlyingStorage.Get(ctx, awsPath+"config/version")
	if err != nil {
		t.Fatal(err)
	}
	if version == nil {
		t.Fatalf("no version found")
	}
}

// TestBackend_E2E_Login_STSRegionValidation checks that bad region names don't cause
// an escape to a malicious server.
func TestBackend_E2E_Login_STSRegionValidation(t *testing.T) {
	ctx := context.Background()
	roleName := "sts-region-test"

	var badRequests atomic.Int32

	// the origin of this test is a flaw in sts endpoint calculation
	// that could allow an attacker to supply a malicious URL, e.g.,
	// 'https://sts.attacker.region:8443?.amazonaws.com'
	// For tests like this, we want it to pass if the problem wasn't fixed,
	// which requires there to be an endpoint to respond.
	badServer := httptest.NewUnstartedServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
		},
	))
	// we need to verify that no outbound connection is made at all, so we need to check
	// _before_ we reach a handler.
	badServer.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			badRequests.Add(1)
		}
	}

	badServer.StartTLS()
	t.Cleanup(badServer.Close)

	// normal vault stuff
	cluster := setupAwsTestCluster(t, ctx)
	client := cluster.Cores[0].Client

	_, err := client.Logical().Write("auth/aws/role/"+roleName, map[string]any{
		"auth_type":               "iam",
		"bound_iam_principal_arn": "arn:aws:iam::123456789012:user/sts-region-test",
		"resolve_aws_unique_ids":  false,
	})
	if err != nil {
		t.Fatalf("failed to create role: %v", err)
	}

	_, err = client.Logical().Write("auth/aws/config/client", map[string]any{
		"use_sts_region_from_client": true,
	})
	if err != nil {
		t.Fatalf("failed to write client config: %v", err)
	}

	// new unauthenticated client
	anon, err := client.Clone()
	anon.ClearToken()

	// bad region
	region := "ignored@" + badServer.Listener.Addr().String() + "#" // @ and # causes the previous and following parts to be ignored

	// We're not executing this request directly - the login data helper wants an http request to extract data from.
	// We have to build the request manually to inject an invalid region.
	request, err := http.NewRequest(http.MethodPost, "https://sts.amazonaws.com/",
		strings.NewReader("Action=GetCallerIdentity&Version=2011-06-15"))
	if err != nil {
		t.Fatalf("failed to create login request data: %v", err)
	}

	// more or less stolen from `defaultLoginData()` in the login tests. We probably don't need
	// all of this to be 'real' since the idea is the server is fake and won't be checking, but...
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=utf-8")
	request.Header.Set("X-Amz-Date", time.Now().UTC().Format("20060102T150405Z"))
	request.Header.Set(iamServerIdHeader, "sts-region-test-vault")
	request.Header.Set("Authorization", fmt.Sprintf(
		"AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/%s/%s/sts/aws4_request, "+
			"SignedHeaders=content-type;host;x-amz-date;x-vault-aws-iam-server-id, "+
			"Signature=00",
		time.Now().UTC().Format("20060102"), region,
	))
	loginData, err := buildCallerIdentityLoginData(request, roleName)
	if err != nil {
		t.Fatalf("failed to create fake request: %v", err)
	}

	resp, err := anon.Logical().Write("auth/aws/login", loginData)

	// server should not have been connected to
	if badRequests.Load() != 0 {
		t.Fatalf("bad request resulted in connecting to fake server")
	}
	// this is fragile, it depends on the wording of the error in generate_credential.go's
	// failure mode. There really isn't a perfect way around this - we're getting
	// an error from the HTTP re-conversion, not any real error from the internal code.
	if err == nil || !strings.Contains(err.Error(), "invalid AWS region") {
		t.Fatalf("expected an error but got: %v", err)
	}
	if resp != nil {
		t.Fatal("got a response, but shouldn't have")
	}
}

func setupAwsTestCluster(t *testing.T, _ context.Context) *vault.TestCluster {
	// create a cluster with the aws auth backend built-in
	coreConfig := &vault.CoreConfig{
		CredentialBackends: map[string]logical.Factory{
			"aws": Factory,
		},
	}
	cluster := vault.NewTestCluster(t, coreConfig, &vault.TestClusterOptions{
		NumCores:    1,
		HandlerFunc: vaulthttp.Handler,
	})

	if len(cluster.Cores) != 1 {
		t.Fatalf("expected exactly one core")
	}
	core := cluster.Cores[0]

	// load the auth plugin
	if err := core.Client.Sys().EnableAuthWithOptions("aws", &api.EnableAuthOptions{
		Type: "aws",
	}); err != nil {
		t.Fatal(err)
	}

	return cluster
}
