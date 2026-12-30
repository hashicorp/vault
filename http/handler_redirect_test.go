// Copyright IBM Corp. 2016, 2026
// SPDX-License-Identifier: BUSL-1.1

package http

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestEscapeAmbiguousLeadingChar verifies that only a redirect target whose
// second byte a browser could read as part of a network-path reference ("//",
// "/\", or a tab, CR or LF that browsers strip) is changed, and that every
// other target, including all ordinary Vault paths, is returned untouched. It
// also verifies that no result, once tab, CR and LF are stripped as browsers
// do, starts with "//" or "/\".
func TestEscapeAmbiguousLeadingChar(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		in   string
		want string
	}{
		{name: "empty", in: "", want: ""},
		{name: "root", in: "/", want: "/"},
		{name: "no leading slash", in: "foo", want: "foo"},
		{name: "ordinary v1 path", in: "/v1/secret/foo", want: "/v1/secret/foo"},
		{name: "ui path", in: "/ui/", want: "/ui/"},
		{name: "path with encoded characters", in: "/v1/a b/c", want: "/v1/a b/c"},
		{name: "backslash later in the path", in: "/v1/a\\b", want: "/v1/a\\b"},
		{name: "backslash second", in: "/\\example.com", want: "/%5Cexample.com"},
		{name: "lone backslash second", in: "/\\", want: "/%5C"},
		{name: "tab second", in: "/\t/example.com", want: "/%09/example.com"},
		{name: "newline second", in: "/\n/example.com", want: "/%0A/example.com"},
		{name: "carriage return second", in: "/\r/example.com", want: "/%0D/example.com"},
		{name: "slash second", in: "//example.com", want: "/%2Fexample.com"},
	}

	stripper := strings.NewReplacer("\t", "", "\n", "", "\r", "")

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := escapeAmbiguousLeadingChar(tc.in)
			require.Equal(t, tc.want, got)

			seen := stripper.Replace(got)
			require.False(t, strings.HasPrefix(seen, "//") || strings.HasPrefix(seen, "/\\"),
				"result %q would be read by a browser as a network-path reference", got)
		})
	}
}
