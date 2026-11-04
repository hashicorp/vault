// Copyright IBM Corp. 2016, 2025
// SPDX-License-Identifier: BUSL-1.1

package awsauth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"

	awsutilint "github.com/hashicorp/vault/internal/awsutil/v2"
	"github.com/hashicorp/vault/sdk/framework"
	"github.com/hashicorp/vault/sdk/logical"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBackend_pathLogin_getCallerIdentityResponse(t *testing.T) {
	responseFromUser := `<GetCallerIdentityResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/">
  <GetCallerIdentityResult>
    <Arn>arn:aws:iam::123456789012:user/MyUserName</Arn>
    <UserId>ASOMETHINGSOMETHINGSOMETHING</UserId>
    <Account>123456789012</Account>
  </GetCallerIdentityResult>
  <ResponseMetadata>
    <RequestId>7f4fc40c-853a-11e6-8848-8d035d01eb87</RequestId>
  </ResponseMetadata>
</GetCallerIdentityResponse>`
	expectedUserArn := "arn:aws:iam::123456789012:user/MyUserName"

	responseFromAssumedRole := `<GetCallerIdentityResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/">
  <GetCallerIdentityResult>
  <Arn>arn:aws:sts::123456789012:assumed-role/RoleName/RoleSessionName</Arn>
  <UserId>ASOMETHINGSOMETHINGELSE:RoleSessionName</UserId>
    <Account>123456789012</Account>
  </GetCallerIdentityResult>
  <ResponseMetadata>
    <RequestId>7f4fc40c-853a-11e6-8848-8d035d01eb87</RequestId>
  </ResponseMetadata>
</GetCallerIdentityResponse>`
	expectedRoleArn := "arn:aws:sts::123456789012:assumed-role/RoleName/RoleSessionName"

	parsedUserResponse, err := parseGetCallerIdentityResponse(responseFromUser)
	if err != nil {
		t.Fatal(err)
	}
	if parsedArn := parsedUserResponse.GetCallerIdentityResult[0].Arn; parsedArn != expectedUserArn {
		t.Errorf("expected to parse arn %#v, got %#v", expectedUserArn, parsedArn)
	}

	parsedRoleResponse, err := parseGetCallerIdentityResponse(responseFromAssumedRole)
	if err != nil {
		t.Fatal(err)
	}
	if parsedArn := parsedRoleResponse.GetCallerIdentityResult[0].Arn; parsedArn != expectedRoleArn {
		t.Errorf("expected to parn arn %#v; got %#v", expectedRoleArn, parsedArn)
	}

	_, err = parseGetCallerIdentityResponse("SomeRandomGibberish")
	if err == nil {
		t.Errorf("expected to NOT parse random giberish, but didn't get an error")
	}
}

func TestBackend_pathLogin_parseIamArn(t *testing.T) {
	testParser := func(inputArn, expectedCanonicalArn string, expectedEntity iamEntity) {
		entity, err := parseIamArn(inputArn)
		if err != nil {
			t.Fatal(err)
		}
		if expectedCanonicalArn != "" && entity.canonicalArn() != expectedCanonicalArn {
			t.Fatalf("expected to canonicalize ARN %q into %q but got %q instead", inputArn, expectedCanonicalArn, entity.canonicalArn())
		}
		if *entity != expectedEntity {
			t.Fatalf("expected to get iamEntity %#v from input ARN %q but instead got %#v", expectedEntity, inputArn, *entity)
		}
	}

	testParser("arn:aws:iam::123456789012:user/UserPath/MyUserName",
		"arn:aws:iam::123456789012:user/MyUserName",
		iamEntity{Partition: "aws", AccountNumber: "123456789012", Type: "user", Path: "UserPath", FriendlyName: "MyUserName"},
	)
	canonicalRoleArn := "arn:aws:iam::123456789012:role/RoleName"
	testParser("arn:aws:sts::123456789012:assumed-role/RoleName/RoleSessionName",
		canonicalRoleArn,
		iamEntity{Partition: "aws", AccountNumber: "123456789012", Type: "assumed-role", FriendlyName: "RoleName", SessionInfo: "RoleSessionName"},
	)
	testParser("arn:aws:iam::123456789012:role/RolePath/RoleName",
		canonicalRoleArn,
		iamEntity{Partition: "aws", AccountNumber: "123456789012", Type: "role", Path: "RolePath", FriendlyName: "RoleName"},
	)
	testParser("arn:aws:iam::123456789012:instance-profile/profilePath/InstanceProfileName",
		"",
		iamEntity{Partition: "aws", AccountNumber: "123456789012", Type: "instance-profile", Path: "profilePath", FriendlyName: "InstanceProfileName"},
	)

	// Test that it properly handles pathological inputs...
	_, err := parseIamArn("")
	if err == nil {
		t.Error("expected error from empty input string")
	}

	_, err = parseIamArn("arn:aws:iam::123456789012:role")
	if err == nil {
		t.Error("expected error from malformed ARN without a role name")
	}

	_, err = parseIamArn("arn:aws:iam")
	if err == nil {
		t.Error("expected error from incomplete ARN (arn:aws:iam)")
	}

	_, err = parseIamArn("arn:aws:iam::1234556789012:/")
	if err == nil {
		t.Error("expected error from empty principal type and no principal name (arn:aws:iam::1234556789012:/)")
	}
	_, err = parseIamArn("arn:aws:sts::1234556789012:assumed-role/role")
	if err == nil {
		t.Error("expected error from malformed assumed role ARN")
	}
}

func TestBackend_validateVaultGetRequestValues(t *testing.T) {
	const canaryHeaderValue = "Vault-Server"

	getHeadersMissing := http.Header{
		"Host": []string{"Foo"},
	}
	getHeadersInvalid := http.Header{
		"Host":            []string{"Foo"},
		iamServerIdHeader: []string{"InvalidValue"},
	}
	getHeadersValid := http.Header{
		"Host":            []string{"Foo"},
		iamServerIdHeader: []string{canaryHeaderValue},
	}
	getQueryValid := url.Values(map[string][]string{
		"X-Amz-Algorithm":  {"AWS4-HMAC-SHA256"},
		"X-Amz-Credential": {"AKIDEXAMPLE/20150830/us-east-1/iam/aws4_request"},
		amzSignedHeaders:   {"host;x-vault-aws-iam-server-id"},
		"X-Amz-Signature":  {"5d672d79c15b13162d9279b0855cfba6789a8edb4c82c400e06b5924a6f2b5d7"},
		"X-Amz-User-Agent": {"aws-sdk-go-v2/1.2.0 os/linux lang/go/1.16 md/GOOS/linux md/GOARCH/amd64"},
		"Action":           {"GetCallerIdentity"},
		"Version":          {"2011-06-15"},
	})
	getQueryUnsigned := url.Values(map[string][]string{
		"X-Amz-Algorithm":  {"AWS4-HMAC-SHA256"},
		"X-Amz-Credential": {"AKIDEXAMPLE/20150830/us-east-1/iam/aws4_request"},
		amzSignedHeaders:   {"host"},
		"X-Amz-Signature":  {"5d672d79c15b13162d9279b0855cfba6789a8edb4c82c400e06b5924a6f2b5d7"},
		"X-Amz-User-Agent": {"aws-sdk-go-v2/1.2.0 os/linux lang/go/1.16 md/GOOS/linux md/GOARCH/amd64"},
		"Action":           {"GetCallerIdentity"},
		"Version":          {"2011-06-15"},
	})
	getQueryNoAction := url.Values(map[string][]string{
		"X-Amz-Algorithm":  {"AWS4-HMAC-SHA256"},
		"X-Amz-Credential": {"AKIDEXAMPLE/20150830/us-east-1/iam/aws4_request"},
		amzSignedHeaders:   {"host;x-vault-aws-iam-server-id"},
		"X-Amz-Signature":  {"5d672d79c15b13162d9279b0855cfba6789a8edb4c82c400e06b5924a6f2b5d7"},
		"X-Amz-User-Agent": {"aws-sdk-go-v2/1.2.0 os/linux lang/go/1.16 md/GOOS/linux md/GOARCH/amd64"},
		"Version":          {"2011-06-15"},
	})
	getQueryInvalidAction := url.Values(map[string][]string{
		"X-Amz-Algorithm":  {"AWS4-HMAC-SHA256"},
		"X-Amz-Credential": {"AKIDEXAMPLE/20150830/us-east-1/iam/aws4_request"},
		amzSignedHeaders:   {"host;x-vault-aws-iam-server-id"},
		"X-Amz-Signature":  {"5d672d79c15b13162d9279b0855cfba6789a8edb4c82c400e06b5924a6f2b5d7"},
		"X-Amz-User-Agent": {"aws-sdk-go-v2/1.2.0 os/linux lang/go/1.16 md/GOOS/linux md/GOARCH/amd64"},
		"Action":           {"GetSessionToken"},
		"Version":          {"2011-06-15"},
	})
	getQueryMultipleActions := url.Values(map[string][]string{
		"X-Amz-Algorithm":  {"AWS4-HMAC-SHA256"},
		"X-Amz-Credential": {"AKIDEXAMPLE/20150830/us-east-1/iam/aws4_request"},
		amzSignedHeaders:   {"host;x-vault-aws-iam-server-id"},
		"X-Amz-Signature":  {"5d672d79c15b13162d9279b0855cfba6789a8edb4c82c400e06b5924a6f2b5d7"},
		"X-Amz-User-Agent": {"aws-sdk-go-v2/1.2.0 os/linux lang/go/1.16 md/GOOS/linux md/GOARCH/amd64"},
		"Action":           {"GetCallerIdentity;GetSessionToken"},
		"Version":          {"2011-06-15"},
	})
	validGetRequestURL, err := url.Parse("https://sts.amazonaws.com/?" + getQueryValid.Encode())
	if err != nil {
		t.Fatalf("error parsing test URL: %v", err)
	}
	unsignedGetRequestURL, err := url.Parse("https://sts.amazonaws.com/?" + getQueryUnsigned.Encode())
	if err != nil {
		t.Fatalf("error parsing test URL: %v", err)
	}
	noActionGetRequestURL, err := url.Parse("https://sts.amazonaws.com/?" + getQueryNoAction.Encode())
	if err != nil {
		t.Fatalf("error parsing test URL: %v", err)
	}
	invalidActionGetRequestURL, err := url.Parse("https://sts.amazonaws.com/?" + getQueryInvalidAction.Encode())
	if err != nil {
		t.Fatalf("error parsing test URL: %v", err)
	}
	multipleActionsGetRequestURL, err := url.Parse("https://sts.amazonaws.com/?" + getQueryMultipleActions.Encode())
	if err != nil {
		t.Fatalf("error parsing test URL: %v", err)
	}

	err = validateVaultHeaderValue(http.MethodGet, getHeadersMissing, validGetRequestURL, canaryHeaderValue)
	if err == nil {
		t.Error("validated GET request with missing Vault header")
	}

	err = validateVaultHeaderValue(http.MethodGet, getHeadersInvalid, validGetRequestURL, canaryHeaderValue)
	if err == nil {
		t.Error("validated GET request with invalid Vault header value")
	}

	err = validateVaultHeaderValue(http.MethodGet, getHeadersValid, unsignedGetRequestURL, canaryHeaderValue)
	if err == nil {
		t.Error("validated GET request with unsigned Vault header")
	}

	err = validateLoginIamRequestUrl(http.MethodGet, noActionGetRequestURL)
	if err == nil {
		t.Error("validated GET request with no Action parameter")
	}

	err = validateLoginIamRequestUrl(http.MethodGet, multipleActionsGetRequestURL)
	if err == nil {
		t.Error("validated GET request with multiple Action parameters")
	}

	err = validateLoginIamRequestUrl(http.MethodGet, invalidActionGetRequestURL)
	if err == nil {
		t.Error("validated GET request with an invalid Action parameter")
	}

	err = validateLoginIamRequestUrl(http.MethodGet, validGetRequestURL)
	if err != nil {
		t.Errorf("did NOT validate valid GET request: %v", err)
	}

	err = validateVaultHeaderValue(http.MethodGet, getHeadersValid, validGetRequestURL, canaryHeaderValue)
	if err != nil {
		t.Errorf("did NOT validate valid GET request: %v", err)
	}
}

func TestBackend_validateVaultPostRequestValues(t *testing.T) {
	const canaryHeaderValue = "Vault-Server"
	postRequestURL, err := url.Parse("https://sts.amazonaws.com/")
	if err != nil {
		t.Fatalf("error parsing test URL: %v", err)
	}
	postHeadersMissing := http.Header{
		"Host":          []string{"Foo"},
		"Authorization": []string{"AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20150830/us-east-1/iam/aws4_request, SignedHeaders=content-type;host;x-amz-date;x-vault-aws-iam-server-id, Signature=5d672d79c15b13162d9279b0855cfba6789a8edb4c82c400e06b5924a6f2b5d7"},
	}
	postHeadersInvalid := http.Header{
		"Host":            []string{"Foo"},
		iamServerIdHeader: []string{"InvalidValue"},
		"Authorization":   []string{"AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20150830/us-east-1/iam/aws4_request, SignedHeaders=content-type;host;x-amz-date;x-vault-aws-iam-server-id, Signature=5d672d79c15b13162d9279b0855cfba6789a8edb4c82c400e06b5924a6f2b5d7"},
	}
	postHeadersUnsigned := http.Header{
		"Host":            []string{"Foo"},
		iamServerIdHeader: []string{canaryHeaderValue},
		"Authorization":   []string{"AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20150830/us-east-1/iam/aws4_request, SignedHeaders=content-type;host;x-amz-date, Signature=5d672d79c15b13162d9279b0855cfba6789a8edb4c82c400e06b5924a6f2b5d7"},
	}
	postHeadersValid := http.Header{
		"Host":            []string{"Foo"},
		iamServerIdHeader: []string{canaryHeaderValue},
		"Authorization":   []string{"AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20150830/us-east-1/iam/aws4_request, SignedHeaders=content-type;host;x-amz-date;x-vault-aws-iam-server-id, Signature=5d672d79c15b13162d9279b0855cfba6789a8edb4c82c400e06b5924a6f2b5d7"},
	}
	postHeadersSplit := http.Header{
		"Host":            []string{"Foo"},
		iamServerIdHeader: []string{canaryHeaderValue},
		"Authorization":   []string{"AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20150830/us-east-1/iam/aws4_request", "SignedHeaders=content-type;host;x-amz-date;x-vault-aws-iam-server-id, Signature=5d672d79c15b13162d9279b0855cfba6789a8edb4c82c400e06b5924a6f2b5d7"},
	}

	err = validateVaultHeaderValue(http.MethodPost, postHeadersMissing, postRequestURL, canaryHeaderValue)
	if err == nil {
		t.Error("validated POST request with missing Vault header")
	}

	err = validateVaultHeaderValue(http.MethodPost, postHeadersInvalid, postRequestURL, canaryHeaderValue)
	if err == nil {
		t.Error("validated POST request with invalid Vault header value")
	}

	err = validateVaultHeaderValue(http.MethodPost, postHeadersUnsigned, postRequestURL, canaryHeaderValue)
	if err == nil {
		t.Error("validated POST request with unsigned Vault header")
	}

	err = validateVaultHeaderValue(http.MethodPost, postHeadersValid, postRequestURL, canaryHeaderValue)
	if err != nil {
		t.Errorf("did NOT validate valid POST request: %v", err)
	}

	err = validateLoginIamRequestUrl(http.MethodPost, postRequestURL)
	if err != nil {
		t.Errorf("did NOT validate valid POST request: %v", err)
	}

	err = validateVaultHeaderValue(http.MethodPost, postHeadersSplit, postRequestURL, canaryHeaderValue)
	if err != nil {
		t.Errorf("did NOT validate valid POST request with split Authorization header: %v", err)
	}
}

// TestBackend_pathLogin_NoClientConfig covers logging in via IAM auth when the
// client config does not exist. This is a regression test to cover potential
// panics when referencing the potentially-nil config in the login handler. For
// details see https://github.com/hashicorp/vault/issues/23361.
func TestBackend_pathLogin_NoClientConfig(t *testing.T) {
	storage := new(logical.InmemStorage)
	config := logical.TestBackendConfig()
	config.StorageView = storage
	config.System = &testSystemView{}

	b, err := Backend(config)
	if err != nil {
		t.Fatal(err)
	}

	err = b.Setup(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}

	// Intentionally left out the client configuration

	roleEntry := &awsRoleEntry{
		RoleID:   "foo",
		Version:  currentRoleStorageVersion,
		AuthType: iamAuthType,
	}
	err = b.setRole(context.Background(), storage, testValidRoleName, roleEntry)
	if err != nil {
		t.Fatal(err)
	}

	loginData, err := defaultLoginData()
	if err != nil {
		t.Fatal(err)
	}
	loginRequest := &logical.Request{
		Operation:  logical.UpdateOperation,
		Path:       "login",
		Storage:    storage,
		Data:       loginData,
		Connection: &logical.Connection{},
	}
	resp, err := b.HandleRequest(context.Background(), loginRequest)
	if err != nil {
		t.Fatalf("expected nil error, got: %v", err)
	}
	if !resp.IsError() {
		t.Fatalf("expected error response, got: %+v", resp)
	}
}

// TestBackend_pathLogin_IAMHeaders tests login with iam_request_headers,
// supporting both base64 encoded string and JSON headers
func TestBackend_pathLogin_IAMHeaders(t *testing.T) {
	storage := &logical.InmemStorage{}
	config := logical.TestBackendConfig()
	config.StorageView = storage
	config.System = &testSystemView{}

	b, err := Backend(config)
	if err != nil {
		t.Fatal(err)
	}

	err = b.Setup(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}

	// sets up a test server to stand in for STS service
	ts := setupIAMTestServer()
	defer ts.Close()

	clientConfigData := map[string]interface{}{
		"iam_server_id_header_value": testVaultHeaderValue,
		"sts_endpoint":               ts.URL,
	}
	clientRequest := &logical.Request{
		Operation: logical.UpdateOperation,
		Path:      "config/client",
		Storage:   storage,
		Data:      clientConfigData,
	}
	_, err = b.HandleRequest(context.Background(), clientRequest)
	if err != nil {
		t.Fatal(err)
	}

	// Configure identity.
	_, err = b.HandleRequest(context.Background(), &logical.Request{
		Operation: logical.UpdateOperation,
		Path:      "config/identity",
		Storage:   storage,
		Data: map[string]interface{}{
			"iam_alias": "role_id",
			"iam_metadata": []string{
				"account_id",
				"auth_type",
				"canonical_arn",
				"client_arn",
				"client_user_id",
				"inferred_aws_region",
				"inferred_entity_id",
				"inferred_entity_type",
				"inferred_hostname",
			},
			"ec2_alias": "role_id",
			"ec2_metadata": []string{
				"account_id",
				"ami_id",
				"instance_id",
				"region",
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// create a role entry
	roleEntry := &awsRoleEntry{
		RoleID:   "foo",
		Version:  currentRoleStorageVersion,
		AuthType: iamAuthType,
	}

	if err := b.setRole(context.Background(), storage, testValidRoleName, roleEntry); err != nil {
		t.Fatalf("failed to set entry: %s", err)
	}

	// create a baseline loginData map structure, including iam_request_headers
	// already base64encoded. This is the "Default" loginData used for all tests.
	// Each sub test can override the map's iam_request_headers entry
	loginData, err := defaultLoginData()
	if err != nil {
		t.Fatal(err)
	}

	expectedAuthMetadata := map[string]string{
		"account_id":     "123456789012",
		"auth_type":      "iam",
		"canonical_arn":  "arn:aws:iam::123456789012:user/valid-role",
		"client_arn":     "arn:aws:iam::123456789012:user/valid-role",
		"client_user_id": "ASOMETHINGSOMETHINGSOMETHING",
	}

	// expected errors for certain tests
	missingHeaderErr := errors.New("error validating X-Vault-AWS-IAM-Server-ID header: missing header \"X-Vault-AWS-IAM-Server-ID\"")
	parsingErr := errors.New("error making upstream request: error parsing STS response")

	testCases := []struct {
		Name      string
		Header    interface{}
		ExpectErr error
	}{
		{
			Name: "Default",
		},
		{
			Name: "Map-complete",
			Header: map[string]interface{}{
				"Content-Length":            "43",
				"Content-Type":              "application/x-www-form-urlencoded; charset=utf-8",
				"User-Agent":                "aws-sdk-go/1.14.24 (go1.11; darwin; amd64)",
				"X-Amz-Date":                "20180910T203328Z",
				"X-Vault-Aws-Iam-Server-Id": "VaultAcceptanceTesting",
				"Authorization":             "AWS4-HMAC-SHA256 Credential=AKIAJPQ466AIIQW4LPSQ/20180910/us-east-1/sts/aws4_request, SignedHeaders=content-length;content-type;host;x-amz-date;x-vault-aws-iam-server-id, Signature=cdef5819b2e97f1ff0f3e898fd2621aa03af00a4ec3e019122c20e5482534bf4",
			},
		},
		{
			Name: "Map-incomplete",
			Header: map[string]interface{}{
				"Content-Length": "43",
				"Content-Type":   "application/x-www-form-urlencoded; charset=utf-8",
				"User-Agent":     "aws-sdk-go/1.14.24 (go1.11; darwin; amd64)",
				"X-Amz-Date":     "20180910T203328Z",
				"Authorization":  "AWS4-HMAC-SHA256 Credential=AKIAJPQ466AIIQW4LPSQ/20180910/us-east-1/sts/aws4_request, SignedHeaders=content-length;content-type;host;x-amz-date;x-vault-aws-iam-server-id, Signature=cdef5819b2e97f1ff0f3e898fd2621aa03af00a4ec3e019122c20e5482534bf4",
			},
			ExpectErr: missingHeaderErr,
		},
		{
			Name: "Map-illegal-header",
			Header: map[string]interface{}{
				"Content-Length":            "43",
				"Content-Type":              "application/x-www-form-urlencoded; charset=utf-8",
				"User-Agent":                "aws-sdk-go/1.14.24 (go1.11; darwin; amd64)",
				"X-Amz-Date":                "20180910T203328Z",
				"Authorization":             "AWS4-HMAC-SHA256 Credential=AKIAJPQ466AIIQW4LPSQ/20180910/us-east-1/sts/aws4_request, SignedHeaders=content-length;content-type;host;x-amz-date;x-vault-aws-iam-server-id, Signature=cdef5819b2e97f1ff0f3e898fd2621aa03af00a4ec3e019122c20e5482534bf4",
				"X-Vault-Aws-Iam-Server-Id": "VaultAcceptanceTesting",
				"X-Amz-Mallory-Header":      "<?xml><h4ck0r/>",
			},
			ExpectErr: errors.New("invalid request header: X-Amz-Mallory-Header"),
		},
		{
			Name: "JSON-complete",
			Header: `{
				"Content-Length":"43",
				"Content-Type":"application/x-www-form-urlencoded; charset=utf-8",
				"User-Agent":"aws-sdk-go/1.14.24 (go1.11; darwin; amd64)",
				"X-Amz-Date":"20180910T203328Z",
				"X-Vault-Aws-Iam-Server-Id": "VaultAcceptanceTesting",
				"Authorization":"AWS4-HMAC-SHA256 Credential=AKIAJPQ466AIIQW4LPSQ/20180910/us-east-1/sts/aws4_request, SignedHeaders=content-length;content-type;host;x-amz-date;x-vault-aws-iam-server-id, Signature=cdef5819b2e97f1ff0f3e898fd2621aa03af00a4ec3e019122c20e5482534bf4"
			}`,
		},
		{
			Name: "JSON-incomplete",
			Header: `{
				"Content-Length":"43",
				"Content-Type":"application/x-www-form-urlencoded; charset=utf-8",
				"User-Agent":"aws-sdk-go/1.14.24 (go1.11; darwin; amd64)",
				"X-Amz-Date":"20180910T203328Z",
				"X-Vault-Aws-Iam-Server-Id": "VaultAcceptanceTesting",
				"Authorization":"AWS4-HMAC-SHA256 Credential=AKIAJPQ466AIIQW4LPSQ/20180910/us-east-1/sts/aws4_request, SignedHeaders=content-length;content-type;host;x-amz-date;x-vault-aws-iam-server-id"
			}`,
			ExpectErr: parsingErr,
		},
		{
			Name:   "Base64-complete",
			Header: base64Complete(),
		},
		{
			Name:      "Base64-incomplete-missing-header",
			Header:    base64MissingVaultID(),
			ExpectErr: missingHeaderErr,
		},
		{
			Name:      "Base64-incomplete-missing-auth-sig",
			Header:    base64MissingAuthField(),
			ExpectErr: parsingErr,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.Name, func(t *testing.T) {
			if tc.Header != nil {
				loginData["iam_request_headers"] = tc.Header
			}

			loginRequest := &logical.Request{
				Operation:  logical.UpdateOperation,
				Path:       "login",
				Storage:    storage,
				Data:       loginData,
				Connection: &logical.Connection{},
			}

			resp, err := b.HandleRequest(context.Background(), loginRequest)
			if err != nil || resp == nil || resp.IsError() {
				if tc.ExpectErr != nil && tc.ExpectErr.Error() == resp.Error().Error() {
					return
				}
				t.Errorf("un expected failed login:\nresp: %#v\n\nerr: %v", resp, err)
			}

			if !reflect.DeepEqual(expectedAuthMetadata, resp.Auth.Alias.Metadata) {
				t.Errorf("expected metadata (%#v) to match (%#v)", expectedAuthMetadata, resp.Auth.Alias.Metadata)
			}
		})
	}
}

// TestBackend_pathLoginRenew_IAMWithoutAuthTypeMetadata verifies that an IAM
// token can still be renewed when auth_type is left out of iam_metadata.
func TestBackend_pathLoginRenew_IAMWithoutAuthTypeMetadata(t *testing.T) {
	storage := &logical.InmemStorage{}
	config := logical.TestBackendConfig()
	config.StorageView = storage
	config.System = &testSystemView{}

	b, err := Backend(config)
	if err != nil {
		t.Fatal(err)
	}

	err = b.Setup(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}

	ts := setupIAMTestServer()
	defer ts.Close()

	_, err = b.HandleRequest(context.Background(), &logical.Request{
		Operation: logical.UpdateOperation,
		Path:      "config/client",
		Storage:   storage,
		Data: map[string]interface{}{
			"iam_server_id_header_value": testVaultHeaderValue,
			"sts_endpoint":               ts.URL,
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	_, err = b.HandleRequest(context.Background(), &logical.Request{
		Operation: logical.UpdateOperation,
		Path:      "config/identity",
		Storage:   storage,
		Data: map[string]interface{}{
			"iam_alias":    "role_id",
			"iam_metadata": []string{"account_id"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	roleEntry := &awsRoleEntry{
		RoleID:   "foo",
		Version:  currentRoleStorageVersion,
		AuthType: iamAuthType,
	}
	if err := b.setRole(context.Background(), storage, testValidRoleName, roleEntry); err != nil {
		t.Fatalf("failed to set entry: %s", err)
	}

	loginData, err := defaultLoginData()
	if err != nil {
		t.Fatal(err)
	}
	resp, err := b.HandleRequest(context.Background(), &logical.Request{
		Operation:  logical.UpdateOperation,
		Path:       "login",
		Storage:    storage,
		Data:       loginData,
		Connection: &logical.Connection{},
	})
	if err != nil || resp == nil || resp.IsError() {
		t.Fatalf("unexpected failed login: resp: %#v, err: %v", resp, err)
	}
	if _, ok := resp.Auth.Metadata["auth_type"]; ok {
		t.Fatalf("auth_type should not be in token metadata: %#v", resp.Auth.Metadata)
	}

	renewReq := generateRenewRequest(storage, resp.Auth)
	emptyLoginFd := &framework.FieldData{
		Raw:    map[string]interface{}{},
		Schema: b.pathLogin().Fields,
	}
	resp, err = b.pathLoginRenew(context.Background(), renewReq, emptyLoginFd)
	if err != nil {
		t.Fatalf("unexpected renew error: %v", err)
	}
	if resp == nil || resp.IsError() {
		t.Fatalf("unexpected renew response: %#v", resp)
	}
}

// TestBackend_pathLogin_IAMRoleResolution tests role resolution for an Iam login
func TestBackend_pathLogin_IAMRoleResolution(t *testing.T) {
	storage := &logical.InmemStorage{}
	config := logical.TestBackendConfig()
	config.StorageView = storage
	config.System = &testSystemView{}

	b, err := Backend(config)
	if err != nil {
		t.Fatal(err)
	}

	err = b.Setup(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}

	// sets up a test server to stand in for STS service
	ts := setupIAMTestServer()
	defer ts.Close()

	clientConfigData := map[string]interface{}{
		"iam_server_id_header_value": testVaultHeaderValue,
		"sts_endpoint":               ts.URL,
	}
	clientRequest := &logical.Request{
		Operation: logical.UpdateOperation,
		Path:      "config/client",
		Storage:   storage,
		Data:      clientConfigData,
	}
	_, err = b.HandleRequest(context.Background(), clientRequest)
	if err != nil {
		t.Fatal(err)
	}

	// Configure identity.
	_, err = b.HandleRequest(context.Background(), &logical.Request{
		Operation: logical.UpdateOperation,
		Path:      "config/identity",
		Storage:   storage,
		Data: map[string]interface{}{
			"iam_alias": "role_id",
			"iam_metadata": []string{
				"account_id",
				"auth_type",
				"canonical_arn",
				"client_arn",
				"client_user_id",
				"inferred_aws_region",
				"inferred_entity_id",
				"inferred_entity_type",
				"inferred_hostname",
			},
			"ec2_alias": "role_id",
			"ec2_metadata": []string{
				"account_id",
				"ami_id",
				"instance_id",
				"region",
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// create a role entry
	roleEntry := &awsRoleEntry{
		RoleID:   "foo",
		Version:  currentRoleStorageVersion,
		AuthType: iamAuthType,
	}

	if err := b.setRole(context.Background(), storage, testValidRoleName, roleEntry); err != nil {
		t.Fatalf("failed to set entry: %s", err)
	}

	// create a baseline loginData map structure, including iam_request_headers
	// already base64encoded. This is the "Default" loginData used for all tests.
	// Each sub test can override the map's iam_request_headers entry
	loginData, err := defaultLoginData()
	if err != nil {
		t.Fatal(err)
	}

	loginRequest := &logical.Request{
		Operation:  logical.ResolveRoleOperation,
		Path:       "login",
		Storage:    storage,
		Data:       loginData,
		Connection: &logical.Connection{},
	}

	resp, err := b.HandleRequest(context.Background(), loginRequest)
	if err != nil || resp == nil || resp.IsError() {
		t.Errorf("unexpected failed role resolution:\nresp: %#v\n\nerr: %v", resp, err)
	}
	if resp.Data["role"] != testValidRoleName {
		t.Fatalf("Role was not as expected. Expected %s, received %s", testValidRoleName, resp.Data["role"])
	}
}

// TestBackend_pathLogin_RoleCacheCaseMismatch verifies the role cache is keyed
// by the lowercased role name, matching storage. A mixed-case login must not
// leave a mixed-case cache entry behind, otherwise the entry survives role
// deletion and a later login with that casing succeeds for a deleted role.
func TestBackend_pathLogin_RoleCacheCaseMismatch(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	storage := &logical.InmemStorage{}
	config := logical.TestBackendConfig()
	config.StorageView = storage
	config.System = &testSystemView{}

	b, err := Backend(config)
	require.NoError(t, err)
	require.NoError(t, b.Setup(ctx, config))

	// Stand in for the STS service.
	ts := setupIAMTestServer()
	defer ts.Close()

	resp, err := b.HandleRequest(ctx, &logical.Request{
		Operation: logical.UpdateOperation,
		Path:      "config/client",
		Storage:   storage,
		Data: map[string]interface{}{
			"iam_server_id_header_value": testVaultHeaderValue,
			"sts_endpoint":               ts.URL,
		},
	})
	require.NoError(t, err)
	require.False(t, resp != nil && resp.IsError(), "config/client failed: %#v", resp)

	resp, err = b.HandleRequest(ctx, &logical.Request{
		Operation: logical.UpdateOperation,
		Path:      "config/identity",
		Storage:   storage,
		Data: map[string]interface{}{
			"iam_alias":    "role_id",
			"iam_metadata": []string{"account_id", "auth_type"},
		},
	})
	require.NoError(t, err)
	require.False(t, resp != nil && resp.IsError(), "config/identity failed: %#v", resp)

	// Set up the role "alice", which is cached under its lowercase name.
	const (
		lowerName = "alice"
		mixedName = "ALice"
	)
	require.NoError(t, b.setRole(ctx, storage, lowerName, &awsRoleEntry{
		RoleID:   "foo",
		Version:  currentRoleStorageVersion,
		AuthType: iamAuthType,
	}))
	require.NotNil(t, b.roleCache.Get(lowerName), "expected a cache entry for %q after role creation", lowerName)
	require.Nil(t, b.roleCache.Get(mixedName), "did not expect a cache entry for %q yet", mixedName)

	loginData, err := defaultLoginData()
	require.NoError(t, err)
	loginData["role"] = mixedName

	login := func() (*logical.Response, error) {
		return b.HandleRequest(ctx, &logical.Request{
			Operation:  logical.UpdateOperation,
			Path:       "login",
			Storage:    storage,
			Data:       loginData,
			Connection: &logical.Connection{},
		})
	}

	// Login with mixed casing succeeds, and must not add a mixed-case cache entry.
	resp, err = login()
	require.NoError(t, err)
	require.NotNil(t, resp)
	require.False(t, resp.IsError(), "first login should succeed: %#v", resp)
	require.NotNil(t, resp.Auth)
	require.NotNil(t, b.roleCache.Get(lowerName), "expected a cache entry for %q after login", lowerName)
	require.Nil(t, b.roleCache.Get(mixedName), "did not expect a cache entry for %q after login", mixedName)

	// Delete the role using the mixed-case name.
	resp, err = b.HandleRequest(ctx, &logical.Request{
		Operation: logical.DeleteOperation,
		Path:      "role/" + mixedName,
		Storage:   storage,
	})
	require.NoError(t, err)
	require.False(t, resp != nil && resp.IsError(), "role delete failed: %#v", resp)

	stored, err := storage.Get(ctx, "role/"+lowerName)
	require.NoError(t, err)
	require.Nil(t, stored, "role should be gone from storage")
	require.Nil(t, b.roleCache.Get(lowerName), "lowercase cache entry should be invalidated")
	require.Nil(t, b.roleCache.Get(mixedName), "stale cache entry for %q remains after delete", mixedName)

	// Login with the deleted role must fail with a role-not-found error.
	resp, err = login()
	require.NoError(t, err)
	require.NotNil(t, resp)
	require.True(t, resp.IsError(), "login should fail for deleted role: %#v", resp.Auth)
	require.Nil(t, resp.Auth)
	require.ErrorContains(t, resp.Error(), "entry for role "+mixedName+" not found")
}

// TestBackend_setRole_NormalizesCacheKey verifies setRole caches under the
// lowercased role name even when called with a mixed-case name.
func TestBackend_setRole_NormalizesCacheKey(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	storage := &logical.InmemStorage{}
	config := logical.TestBackendConfig()
	config.StorageView = storage
	config.System = &testSystemView{}

	b, err := Backend(config)
	require.NoError(t, err)
	require.NoError(t, b.Setup(ctx, config))

	require.NoError(t, b.setRole(ctx, storage, "ALice", &awsRoleEntry{
		RoleID:   "foo",
		Version:  currentRoleStorageVersion,
		AuthType: iamAuthType,
	}))

	stored, err := storage.Get(ctx, "role/alice")
	require.NoError(t, err)
	require.NotNil(t, stored, "role should be stored under the lowercase key")
	require.NotNil(t, b.roleCache.Get("alice"), "expected a cache entry for the lowercase name")
	require.Nil(t, b.roleCache.Get("ALice"), "did not expect a cache entry for the mixed-case name")
}

func TestBackend_defaultAliasMetadata(t *testing.T) {
	storage := &logical.InmemStorage{}
	config := logical.TestBackendConfig()
	config.StorageView = storage
	config.System = &testSystemView{}

	b, err := Backend(config)
	if err != nil {
		t.Fatal(err)
	}

	err = b.Setup(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}

	// sets up a test server to stand in for STS service
	ts := setupIAMTestServer()
	defer ts.Close()

	clientConfigData := map[string]interface{}{
		"iam_server_id_header_value": testVaultHeaderValue,
		"sts_endpoint":               ts.URL,
	}
	clientRequest := &logical.Request{
		Operation: logical.UpdateOperation,
		Path:      "config/client",
		Storage:   storage,
		Data:      clientConfigData,
	}
	_, err = b.HandleRequest(context.Background(), clientRequest)
	if err != nil {
		t.Fatal(err)
	}

	// Configure identity.
	_, err = b.HandleRequest(context.Background(), &logical.Request{
		Operation: logical.UpdateOperation,
		Path:      "config/identity",
		Storage:   storage,
		Data: map[string]interface{}{
			"iam_alias": "role_id",
			"ec2_alias": "role_id",
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// create a role entry
	roleEntry := &awsRoleEntry{
		RoleID:   "foo",
		Version:  currentRoleStorageVersion,
		AuthType: iamAuthType,
	}

	if err := b.setRole(context.Background(), storage, testValidRoleName, roleEntry); err != nil {
		t.Fatalf("failed to set entry: %s", err)
	}

	// create a baseline loginData map structure, including iam_request_headers
	// already base64encoded. This is the "Default" loginData used for all tests.
	// Each sub test can override the map's iam_request_headers entry
	loginData, err := defaultLoginData()
	if err != nil {
		t.Fatal(err)
	}

	expectedAliasMetadata := map[string]string{
		"account_id": "123456789012",
		"auth_type":  "iam",
	}

	testCases := []struct {
		Name      string
		Header    interface{}
		ExpectErr error
	}{
		{
			Name: "Default",
		},
		{
			Name: "Map-complete",
			Header: map[string]interface{}{
				"Content-Length":            "43",
				"Content-Type":              "application/x-www-form-urlencoded; charset=utf-8",
				"User-Agent":                "aws-sdk-go/1.14.24 (go1.11; darwin; amd64)",
				"X-Amz-Date":                "20180910T203328Z",
				"X-Vault-Aws-Iam-Server-Id": "VaultAcceptanceTesting",
				"Authorization":             "AWS4-HMAC-SHA256 Credential=AKIAJPQ466AIIQW4LPSQ/20180910/us-east-1/sts/aws4_request, SignedHeaders=content-length;content-type;host;x-amz-date;x-vault-aws-iam-server-id, Signature=cdef5819b2e97f1ff0f3e898fd2621aa03af00a4ec3e019122c20e5482534bf4",
			},
		},
		{
			Name: "JSON-complete",
			Header: `{
				"Content-Length":"43",
				"Content-Type":"application/x-www-form-urlencoded; charset=utf-8",
				"User-Agent":"aws-sdk-go/1.14.24 (go1.11; darwin; amd64)",
				"X-Amz-Date":"20180910T203328Z",
				"X-Vault-Aws-Iam-Server-Id": "VaultAcceptanceTesting",
				"Authorization":"AWS4-HMAC-SHA256 Credential=AKIAJPQ466AIIQW4LPSQ/20180910/us-east-1/sts/aws4_request, SignedHeaders=content-length;content-type;host;x-amz-date;x-vault-aws-iam-server-id, Signature=cdef5819b2e97f1ff0f3e898fd2621aa03af00a4ec3e019122c20e5482534bf4"
			}`,
		},
		{
			Name:   "Base64-complete",
			Header: base64Complete(),
		},
	}

	for _, tc := range testCases {
		t.Run(tc.Name, func(t *testing.T) {
			if tc.Header != nil {
				loginData["iam_request_headers"] = tc.Header
			}

			loginRequest := &logical.Request{
				Operation:  logical.UpdateOperation,
				Path:       "login",
				Storage:    storage,
				Data:       loginData,
				Connection: &logical.Connection{},
			}

			resp, err := b.HandleRequest(context.Background(), loginRequest)
			if err != nil || resp == nil || resp.IsError() {
				if tc.ExpectErr != nil && tc.ExpectErr.Error() == resp.Error().Error() {
					return
				}
				t.Errorf("un expected failed login:\nresp: %#v\n\nerr: %v", resp, err)
			}

			if !reflect.DeepEqual(expectedAliasMetadata, resp.Auth.Alias.Metadata) {
				t.Errorf("expected metadata (%#v) to match (%#v)", expectedAliasMetadata, resp.Auth.Alias.Metadata)
			}
		})
	}
}

func TestRegionFromHeader(t *testing.T) {
	tcs := map[string]struct {
		header              string
		expectedRegion      string
		expectedSTSEndpoint string
	}{
		"us-east-1": {
			header:              "AWS4-HMAC-SHA256 Credential=AAAAAAAAAAAAAAAAAAAA/20230719/us-east-1/sts/aws4_request, SignedHeaders=content-length;content-type;host;x-amz-date, Signature=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			expectedRegion:      "us-east-1",
			expectedSTSEndpoint: "https://sts.us-east-1.amazonaws.com",
		},
		"us-west-2": {
			header:              "AWS4-HMAC-SHA256 Credential=AAAAAAAAAAAAAAAAAAAA/20230719/us-west-2/sts/aws4_request, SignedHeaders=content-length;content-type;host;x-amz-date, Signature=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			expectedRegion:      "us-west-2",
			expectedSTSEndpoint: "https://sts.us-west-2.amazonaws.com",
		},
		"ap-northeast-3": {
			header:              "AWS4-HMAC-SHA256 Credential=AAAAAAAAAAAAAAAAAAAA/20230719/ap-northeast-3/sts/aws4_request, SignedHeaders=content-length;content-type;host;x-amz-date, Signature=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			expectedRegion:      "ap-northeast-3",
			expectedSTSEndpoint: "https://sts.ap-northeast-3.amazonaws.com",
		},
		"us-gov-east-1": {
			header:              "AWS4-HMAC-SHA256 Credential=AAAAAAAAAAAAAAAAAAAA/20230719/us-gov-east-1/sts/aws4_request, SignedHeaders=content-length;content-type;host;x-amz-date, Signature=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			expectedRegion:      "us-gov-east-1",
			expectedSTSEndpoint: "https://sts.us-gov-east-1.amazonaws.com",
		},
	}
	for name, tc := range tcs {
		t.Run(name, func(t *testing.T) {
			region, err := awsRegionFromHeader(tc.header)
			assert.NoError(t, err)
			assert.Equal(t, tc.expectedRegion, region)

			stsEndpoint, err := awsutilint.STSRegionalEndpoint(context.Background(), region)
			assert.NoError(t, err)
			assert.Equal(t, tc.expectedSTSEndpoint, stsEndpoint)
		})
	}

	t.Run("invalid-header", func(t *testing.T) {
		region, err := awsRegionFromHeader("this-is-an-invalid-header/foobar")
		assert.EqualError(t, err, "invalid header format")
		assert.Empty(t, region)
	})

	t.Run("invalid-region", func(t *testing.T) {
		// Endpoint resolution is offline and always yields an sts.<region>.amazonaws.com
		// URL, so a bogus region is safe: it can't leave the AWS STS domain and would
		// only fail later at the actual GetCallerIdentity call.
		endpoint, err := awsutilint.STSRegionalEndpoint(context.Background(), "fake-region-1")
		assert.NoError(t, err)
		assert.Equal(t, "https://sts.fake-region-1.amazonaws.com", endpoint)
	})
}

// TestBackend_pathLogin_PKCS7Validation verifies that the size limit rejects
// oversized inputs without rejecting valid signed identity documents.
func TestBackend_pathLogin_PKCS7Validation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		input   string
		wantErr string
	}{
		// these first two errors are from parsing, not validating, so reaching this error
		// means the validation passed.
		{"short", "AAAA", "failed to parse the BER encoded PKCS#7 signature:"},
		{"size limit", strings.Repeat("A", maxPKCS7SignatureSize), "failed to parse the BER encoded PKCS#7 signature:"},
		{"oversized", strings.Repeat("A", maxPKCS7SignatureSize+1), "PKCS#7 signature exceeds maximum size"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx := context.Background()
			config := logical.TestBackendConfig()
			config.StorageView = &logical.InmemStorage{}
			b, err := Factory(ctx, config)
			assert.NoError(t, err, "unexpected error creating backend")
			t.Cleanup(func() { b.Cleanup(ctx) })

			// fake request with just pkcs7
			resp, err := b.HandleRequest(ctx, &logical.Request{
				Operation: logical.UpdateOperation,
				Path:      "login",
				Storage:   config.StorageView,
				Data:      map[string]any{"pkcs7": tc.input},
			})
			assert.ErrorContains(t, err, tc.wantErr, "reject unsafe PKCS#7 input")
			assert.Nil(t, resp, "invalid input must not authenticate")
		})
	}
}

func defaultLoginData() (map[string]interface{}, error) {
	body := "Action=GetCallerIdentity&Version=2011-06-15"
	req, err := http.NewRequest(http.MethodPost, "https://sts.amazonaws.com/", strings.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Add("Content-Type", "application/x-www-form-urlencoded; charset=utf-8")
	req.Header.Add("X-Amz-Date", "20180910T203328Z")
	req.Header.Add(iamServerIdHeader, testVaultHeaderValue)
	req.Header.Add("Authorization", fmt.Sprintf("%s,%s,%s",
		"AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20150830/us-east-1/iam/aws4_request",
		"SignedHeaders=content-type;host;x-amz-date;x-vault-aws-iam-server-id",
		"Signature=5d672d79c15b13162d9279b0855cfba6789a8edb4c82c400e06b5924a6f2b5d7"))

	return buildCallerIdentityLoginData(req, testValidRoleName)
}

// setupIAMTestServer configures httptest server to intercept and respond to the
// IAM login path's invocation of submitCallerIdentityRequest (which does not
// use the AWS SDK), which receieves the mocked response responseFromUser
// containing user information matching the role.
func setupIAMTestServer() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		responseString := `<GetCallerIdentityResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/">
  <GetCallerIdentityResult>
    <Arn>arn:aws:iam::123456789012:user/valid-role</Arn>
    <UserId>ASOMETHINGSOMETHINGSOMETHING</UserId>
    <Account>123456789012</Account>
  </GetCallerIdentityResult>
  <ResponseMetadata>
    <RequestId>7f4fc40c-853a-11e6-8848-8d035d01eb87</RequestId>
  </ResponseMetadata>
</GetCallerIdentityResponse>
`

		auth := r.Header.Get("Authorization")
		parts := strings.Split(auth, ",")
		for i, s := range parts {
			s = strings.TrimSpace(s)
			key := strings.Split(s, "=")
			parts[i] = key[0]
		}

		// verify the "Authorization" header contains all the expected parts
		expectedAuthParts := []string{"AWS4-HMAC-SHA256 Credential", "SignedHeaders", "Signature"}
		var matchingCount int
		for _, v := range parts {
			for _, z := range expectedAuthParts {
				if z == v {
					matchingCount++
				}
			}
		}
		if matchingCount != len(expectedAuthParts) {
			responseString = "missing auth parts"
		}
		w.Header().Add("Content-Type", "text/xml")
		fmt.Fprintln(w, responseString)
	}))
}

// base64Complete returns a base64 encoded auth header as expected
func base64Complete() string {
	min := `{"Authorization":["AWS4-HMAC-SHA256 Credential=AKIAJPQ466AIIQW4LPSQ/20180907/us-east-1/sts/aws4_request, SignedHeaders=content-length;content-type;host;x-amz-date;x-vault-aws-iam-server-id, Signature=97086b0531854844099fc52733fa2c88a2bfb54b2689600c6e249358a8353b52"],"Content-Length":["43"],"Content-Type":["application/x-www-form-urlencoded; charset=utf-8"],"User-Agent":["aws-sdk-go/1.14.24 (go1.11; darwin; amd64)"],"X-Amz-Date":["20180907T222145Z"],"X-Vault-Aws-Iam-Server-Id":["VaultAcceptanceTesting"]}`
	return min
}

// base64MissingVaultID returns a base64 encoded auth header, that omits the
// Vault ID header
func base64MissingVaultID() string {
	min := `{"Authorization":["AWS4-HMAC-SHA256 Credential=AKIAJPQ466AIIQW4LPSQ/20180907/us-east-1/sts/aws4_request, SignedHeaders=content-length;content-type;host;x-amz-date;x-vault-aws-iam-server-id, Signature=97086b0531854844099fc52733fa2c88a2bfb54b2689600c6e249358a8353b52"],"Content-Length":["43"],"Content-Type":["application/x-www-form-urlencoded; charset=utf-8"],"User-Agent":["aws-sdk-go/1.14.24 (go1.11; darwin; amd64)"],"X-Amz-Date":["20180907T222145Z"]}`
	return min
}

// base64MissingAuthField returns a base64 encoded Auth header, that omits the
// "Signature" part
func base64MissingAuthField() string {
	min := `{"Authorization":["AWS4-HMAC-SHA256 Credential=AKIAJPQ466AIIQW4LPSQ/20180907/us-east-1/sts/aws4_request, SignedHeaders=content-length;content-type;host;x-amz-date;x-vault-aws-iam-server-id"],"Content-Length":["43"],"Content-Type":["application/x-www-form-urlencoded; charset=utf-8"],"User-Agent":["aws-sdk-go/1.14.24 (go1.11; darwin; amd64)"],"X-Amz-Date":["20180907T222145Z"],"X-Vault-Aws-Iam-Server-Id":["VaultAcceptanceTesting"]}`
	return min
}
