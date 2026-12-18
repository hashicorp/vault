// Copyright IBM Corp. 2016, 2026
// SPDX-License-Identifier: BUSL-1.1

package awsutil

import (
	"context"
	"testing"
)

// TestSTSLoginEndpoint verifies that STSLoginEndpoint resolves the correct
// regional STS endpoint URL for a given region, including the global and
// China partition cases.
func TestSTSLoginEndpoint(t *testing.T) {
	cases := map[string]string{
		"us-east-1":  "https://sts.amazonaws.com/",
		"us-west-2":  "https://sts.us-west-2.amazonaws.com/",
		"eu-west-1":  "https://sts.eu-west-1.amazonaws.com/",
		"cn-north-1": "https://sts.cn-north-1.amazonaws.com.cn/",
	}
	for region, want := range cases {
		t.Run(region, func(t *testing.T) {
			got, err := STSLoginEndpoint(context.Background(), region)
			if err != nil {
				t.Fatalf("unexpected error for region %q: %v", region, err)
			}
			if got != want {
				t.Fatalf("region %q: got %q, want %q", region, got, want)
			}
		})
	}
}

// TestSTSRegionalEndpoint verifies that we retrieve the correct endpoint etc etc etc TODO
// In particular, these tests attempt to cover issue SECVULN-59109, where a bad actor could cause
// unwanted values to be returned here.
func TestSTSRegionalEndpoint(t *testing.T) {
	cases := map[string]struct {
		region  string
		result  string
		wantErr bool
	}{
		"us-east-1":               {"us-east-1", "https://sts.us-east-1.amazonaws.com", false},
		"eu-west-1":               {"eu-west-1", "https://sts.eu-west-1.amazonaws.com", false},
		"us-gov-east-1":           {"us-gov-east-1", "https://sts.us-gov-east-1.amazonaws.com", false},
		"cn-north-1":              {"cn-north-1", "https://sts.cn-north-1.amazonaws.com.cn", false},
		"empty":                   {"", "", true},
		"at-sign":                 {"invalid@region", "", true},
		"octothorpe":              {"invalid#region", "", true},
		"question-mark":           {"invalid?region", "", true},
		"forward-slash":           {"invalid/region", "", true},
		"backslash":               {"invalid\\region", "", true},
		"encoded":                 {"invalid%40region", "", true},
		"direct-url":              {"invalid.com", "", true},
		"a-colon":                 {`invalid-region.com:8080`, "", true},
		"some-weird-thing":        {`invalid-region.com:8080\" --`, "", true},
		"another-escape-attempt":  {`'invalid-region.com:8443?`, "", true},
		"another-escaped-attempt": {`'invalid-region.com:8443%63`, "", true},
	}

	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			endpoint, err := STSRegionalEndpoint(context.Background(), c.region)
			if !c.wantErr && err != nil {
				t.Fatalf("unexpected error for region %q: %v", c.region, err)
			} else if c.wantErr && err == nil {
				t.Fatalf("expected error for region %q, but got result %q", c.region, endpoint)
			}
			if endpoint != c.result {
				t.Fatalf("region %q: got %q, want %q", c.region, endpoint, c.result)
			}
		})
	}
}
