// Copyright IBM Corp. 2016, 2025
// SPDX-License-Identifier: BUSL-1.1

package issuing

import (
	"crypto/x509"
	"testing"
	"time"

	"github.com/hashicorp/vault/sdk/helper/certutil"
	"github.com/hashicorp/vault/sdk/logical"
	"github.com/stretchr/testify/require"
)

// Test_wildHostnameRegex tests the wildHostnameRegex regular expression against a variety of
// valid and invalid hostnames.
func Test_wildHostnameRegex(t *testing.T) {
	tests := []struct {
		name     string
		hostname string
		want     bool
	}{
		// Valid hostnames without wildcards - with trailing dot
		{
			name:     "simple domain with dot",
			hostname: "example.com.",
			want:     true,
		},
		{
			name:     "subdomain with dot",
			hostname: "www.example.com.",
			want:     true,
		},
		{
			name:     "multi-level subdomain with dot",
			hostname: "api.v1.example.com.",
			want:     true,
		},
		{
			name:     "single label with dot",
			hostname: "localhost.",
			want:     true,
		},

		// Valid hostnames without wildcards - without trailing dot
		{
			name:     "simple domain without dot",
			hostname: "example.com",
			want:     true,
		},
		{
			name:     "subdomain without dot",
			hostname: "www.example.com",
			want:     true,
		},
		{
			name:     "multi-level subdomain without dot",
			hostname: "api.v1.example.com",
			want:     true,
		},
		{
			name:     "single label without dot",
			hostname: "localhost",
			want:     true,
		},
		{
			name:     "hyphenated domain",
			hostname: "my-domain.example.com",
			want:     true,
		},
		{
			name:     "numeric in domain",
			hostname: "server123.example.com",
			want:     true,
		},

		// Valid wildcards - entire label
		{
			name:     "wildcard entire first label",
			hostname: "*.example.com",
			want:     true,
		},
		{
			name:     "wildcard entire first label with dot",
			hostname: "*.example.com.",
			want:     true,
		},
		{
			name:     "wildcard entire label multi-level",
			hostname: "*.api.example.com",
			want:     true,
		},

		// Valid wildcards - start of label
		{
			name:     "wildcard at start of label",
			hostname: "*test.example.com",
			want:     true,
		},
		{
			name:     "wildcard at start with numbers",
			hostname: "*123.example.com",
			want:     true,
		},
		{
			name:     "wildcard at start alphanumeric",
			hostname: "*abc123.example.com",
			want:     true,
		},

		// Valid wildcards - end of label
		{
			name:     "wildcard at end of label",
			hostname: "test*.example.com",
			want:     true,
		},
		{
			name:     "wildcard at end with numbers",
			hostname: "123*.example.com",
			want:     true,
		},
		{
			name:     "wildcard at end alphanumeric",
			hostname: "abc123*.example.com",
			want:     true,
		},

		// Valid wildcards - middle of label
		{
			name:     "wildcard in middle of label",
			hostname: "test*server.example.com",
			want:     true,
		},
		{
			name:     "wildcard in middle with numbers",
			hostname: "api*v1.example.com",
			want:     true,
		},
		{
			name:     "wildcard in middle complex",
			hostname: "my*server.example.com",
			want:     true,
		},

		// Invalid cases - hyphens adjacent to wildcards (labels can't start/end with hyphen)
		{
			name:     "wildcard at start with hyphen after",
			hostname: "*-server.example.com",
			want:     false,
		},
		{
			name:     "wildcard at end with hyphen before",
			hostname: "server-*.example.com",
			want:     false,
		},
		{
			name:     "wildcard in middle with hyphens",
			hostname: "my-*-server.example.com",
			want:     false,
		},

		// Invalid cases - wildcard in wrong position
		{
			name:     "wildcard in second label",
			hostname: "example.*.com",
			want:     false,
		},
		{
			name:     "wildcard in last label",
			hostname: "example.com*",
			want:     false,
		},
		{
			name:     "wildcard in TLD",
			hostname: "example.*",
			want:     false,
		},

		// Invalid cases - multiple wildcards
		{
			name:     "multiple wildcards in same label",
			hostname: "*test*",
			want:     false,
		},
		{
			name:     "multiple wildcard labels",
			hostname: "*.*.example.com",
			want:     false,
		},

		// Invalid cases - empty or malformed
		{
			name:     "empty string",
			hostname: "",
			want:     false,
		},
		{
			name:     "just dot",
			hostname: ".",
			want:     false,
		},
		{
			name:     "double dots",
			hostname: "example..com",
			want:     false,
		},

		// Invalid cases - invalid characters
		{
			name:     "underscore in domain",
			hostname: "test_server.example.com",
			want:     false,
		},
		{
			name:     "space in domain",
			hostname: "test server.example.com",
			want:     false,
		},
		{
			name:     "special char in domain",
			hostname: "test@server.example.com",
			want:     false,
		},

		// Edge cases - label boundaries
		{
			name:     "label starting with hyphen",
			hostname: "-test.example.com",
			want:     false,
		},
		{
			name:     "label ending with hyphen",
			hostname: "test-.example.com",
			want:     false,
		},
		{
			name:     "single character label",
			hostname: "a.example.com",
			want:     true,
		},
		{
			name:     "single digit label",
			hostname: "1.example.com",
			want:     true,
		},

		// Edge cases - wildcard combinations
		{
			name:     "wildcard with single char after",
			hostname: "*a.example.com",
			want:     true,
		},
		{
			name:     "wildcard with single char before",
			hostname: "a*.example.com",
			want:     true,
		},
		{
			name:     "wildcard between single chars",
			hostname: "a*b.example.com",
			want:     true,
		},

		// Complex valid cases
		{
			name:     "long subdomain chain",
			hostname: "service.api.v2.prod.example.com",
			want:     true,
		},
		{
			name:     "wildcard in long chain",
			hostname: "*service.api.v2.prod.example.com",
			want:     true,
		},
		{
			name:     "alphanumeric with hyphens",
			hostname: "my-api-v2-test.example.com",
			want:     true,
		},

		// Invalid - wildcard not in leftmost label
		{
			name:     "wildcard in middle of hostname",
			hostname: "api.*.example.com",
			want:     false,
		},
		{
			name:     "wildcard at end of hostname",
			hostname: "api.example.*.com",
			want:     false,
		},

		// Edge cases - only wildcard
		{
			name:     "only wildcard",
			hostname: "*",
			want:     false,
		},
		{
			name:     "wildcard with dot",
			hostname: "*.",
			want:     false,
		},

		// Edge cases - wildcard without domain
		{
			name:     "wildcard label only",
			hostname: "*..",
			want:     false,
		},

		// Valid - wildcard with minimal domain
		{
			name:     "wildcard with single label domain",
			hostname: "*.com",
			want:     true,
		},
		{
			name:     "wildcard pattern with single label domain",
			hostname: "*test.com",
			want:     true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := wildHostnameRegex.MatchString(tt.hostname)
			require.Equal(t, tt.want, got, "wildHostnameRegex.MatchString(%q) = %v, want %v", tt.hostname, got, tt.want)
		})
	}
}

type stubCertNotAfterInput struct {
	ttl         int
	notAfter    string
	hasNotAfter bool
}

func (s stubCertNotAfterInput) GetTTL() int {
	return s.ttl
}

func (s stubCertNotAfterInput) GetOptionalNotAfter() (interface{}, bool) {
	if !s.hasNotAfter {
		return nil, false
	}
	return s.notAfter, true
}

func testCABundle(notAfter time.Time, behavior certutil.NotAfterBehavior) *certutil.CAInfoBundle {
	return &certutil.CAInfoBundle{
		ParsedCertBundle: certutil.ParsedCertBundle{
			Certificate: &x509.Certificate{
				NotBefore: time.Now().Add(-24 * time.Hour),
				NotAfter:  notAfter,
			},
		},
		LeafNotAfterBehavior: behavior,
	}
}

func TestApplyIssuerLeafNotAfterBehavior_TruncateExpiredCA(t *testing.T) {
	t.Parallel()

	requestedNotAfter := time.Now().Add(time.Hour)

	t.Run("recently expired CA", func(t *testing.T) {
		caNotAfter := time.Now().Add(-5 * time.Second)
		caSign := testCABundle(caNotAfter, certutil.TruncateNotAfterBehavior)

		got, err := ApplyIssuerLeafNotAfterBehavior(caSign, requestedNotAfter)
		require.Error(t, err, "truncate against a recently expired CA must not return an expired notAfter")
		require.True(t, got.IsZero())
		require.ErrorContains(t, err, "CA certificate expired")
	})

	t.Run("long expired CA", func(t *testing.T) {
		caNotAfter := time.Now().Add(-2 * time.Hour)
		caSign := testCABundle(caNotAfter, certutil.TruncateNotAfterBehavior)

		got, err := ApplyIssuerLeafNotAfterBehavior(caSign, requestedNotAfter)
		require.Error(t, err, "truncate against a long-expired CA must not return an expired notAfter")
		require.True(t, got.IsZero())
		require.ErrorContains(t, err, "CA certificate expired")
	})

	t.Run("valid CA still truncates", func(t *testing.T) {
		caNotAfter := time.Now().Add(10 * time.Minute).UTC().Truncate(time.Second)
		caSign := testCABundle(caNotAfter, certutil.TruncateNotAfterBehavior)

		got, err := ApplyIssuerLeafNotAfterBehavior(caSign, requestedNotAfter)
		require.NoError(t, err)
		require.True(t, got.Equal(caNotAfter), "expected truncated notAfter %v, got %v", caNotAfter, got)
	})

	t.Run("permit leaves requested notAfter unchanged", func(t *testing.T) {
		caNotAfter := time.Now().Add(-5 * time.Second)
		caSign := testCABundle(caNotAfter, certutil.PermitNotAfterBehavior)

		got, err := ApplyIssuerLeafNotAfterBehavior(caSign, requestedNotAfter)
		require.NoError(t, err)
		require.True(t, got.Equal(requestedNotAfter), "permit must keep the requested notAfter")
	})
}

func TestGetCertificateNotAfter_TruncateExpiredCA(t *testing.T) {
	t.Parallel()

	sysView := logical.StaticSystemView{
		DefaultLeaseTTLVal: time.Hour,
		MaxLeaseTTLVal:     24 * time.Hour,
	}
	role := &RoleEntry{
		TTL:               time.Hour,
		MaxTTL:            24 * time.Hour,
		NotBeforeDuration: 30 * time.Second,
	}
	input := stubCertNotAfterInput{ttl: 3600}

	t.Run("recently expired CA within NotBeforeDuration", func(t *testing.T) {
		caSign := testCABundle(time.Now().Add(-5*time.Second), certutil.TruncateNotAfterBehavior)

		got, _, err := GetCertificateNotAfter(sysView, role, input, caSign)
		require.Error(t, err, "issuance must fail when truncate would copy an expired CA notAfter still after notBefore")
		require.True(t, got.IsZero())
		require.ErrorContains(t, err, "CA certificate expired")
	})

	t.Run("long expired CA", func(t *testing.T) {
		caSign := testCABundle(time.Now().Add(-2*time.Hour), certutil.TruncateNotAfterBehavior)

		got, _, err := GetCertificateNotAfter(sysView, role, input, caSign)
		require.Error(t, err, "issuance must fail when the signing CA is long expired")
		require.True(t, got.IsZero())
		require.ErrorContains(t, err, "CA certificate expired")
	})

	t.Run("valid CA still truncates", func(t *testing.T) {
		caNotAfter := time.Now().Add(10 * time.Minute).UTC().Truncate(time.Second)
		caSign := testCABundle(caNotAfter, certutil.TruncateNotAfterBehavior)

		got, _, err := GetCertificateNotAfter(sysView, role, input, caSign)
		require.NoError(t, err)
		require.True(t, got.Equal(caNotAfter), "expected truncated notAfter %v, got %v", caNotAfter, got)
	})

	t.Run("permit behavior unchanged with expired CA", func(t *testing.T) {
		caSign := testCABundle(time.Now().Add(-5*time.Second), certutil.PermitNotAfterBehavior)

		got, _, err := GetCertificateNotAfter(sysView, role, input, caSign)
		require.NoError(t, err)
		require.True(t, got.After(time.Now()), "permit must still allow a future notAfter past CA expiry")
	})
}

// Made with Bob
