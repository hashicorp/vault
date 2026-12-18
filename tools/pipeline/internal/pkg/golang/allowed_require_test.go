// Copyright IBM Corp. 2026
// SPDX-License-Identifier: BUSL-1.1

package golang

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestParseAllowedRequire verifies that only well-formed path:a:b values with
// valid semantic versions are accepted.
func TestParseAllowedRequire(t *testing.T) {
	t.Parallel()

	const mod = "github.com/hashicorp/vault-plugin-secrets-azure"
	for name, test := range map[string]struct {
		in     string
		want   AllowedRequire
		errHas string
	}{
		"valid": {in: mod + ":v0.23.0:v0.25.0", want: AllowedRequire{mod, "v0.23.0", "v0.25.0"}},
		"pseudo version": {
			in:   mod + ":v0.0.0-20240101000000-abcdef123456:v0.25.0",
			want: AllowedRequire{mod, "v0.0.0-20240101000000-abcdef123456", "v0.25.0"},
		},
		"typo version":    {in: mod + ":v0.23.0:v.25.0", errHas: "not a valid semantic version"},
		"missing version": {in: mod + ":v0.23.0", errHas: "expected module-path"},
		"extra part":      {in: mod + ":v0.23.0:v0.25.0:v1.0.0", errHas: "expected module-path"},
		"empty b":         {in: mod + ":v0.23.0:", errHas: "not a valid semantic version"},
		"no v prefix":     {in: mod + ":0.23.0:v0.25.0", errHas: "not a valid semantic version"},
		"glob path":       {in: "github.com/hashicorp/*:v0.23.0:v0.25.0", errHas: "invalid"},
		"empty":           {in: "", errHas: "expected module-path"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got, err := ParseAllowedRequire(test.in)
			if test.errHas != "" {
				require.ErrorContains(t, err, test.errHas)
				return
			}
			require.NoError(t, err)
			require.Equal(t, test.want, got)
		})
	}
}

// TestParseAllowedRequires verifies that identical duplicates collapse and
// conflicting entries for one module are rejected.
func TestParseAllowedRequires(t *testing.T) {
	t.Parallel()

	const mod = "github.com/a/b"
	got, err := ParseAllowedRequires([]string{mod + ":v1.0.0:v1.1.0", mod + ":v1.0.0:v1.1.0"})
	require.NoError(t, err)
	require.Len(t, got, 1)

	_, err = ParseAllowedRequires([]string{mod + ":v1.0.0:v1.1.0", mod + ":v1.0.0:v1.2.0"})
	require.ErrorContains(t, err, "conflicting")
}

// TestDiffModFiles_AllowRequire verifies that an allowed require drift is only
// suppressed when both the A and B versions match, in either comparison order.
func TestDiffModFiles_AllowRequire(t *testing.T) {
	t.Parallel()

	src := func(v string) *ModSource {
		return &ModSource{Name: "go.mod", Data: []byte("module x\n\ngo 1.22\n\nrequire github.com/a/b " + v + "\n")}
	}
	allow := func(a, b string) []AllowedRequire {
		return []AllowedRequire{{Path: "github.com/a/b", AVersion: a, BVersion: b}}
	}

	for name, test := range map[string]struct {
		allowed []AllowedRequire
		a, b    string
		diffs   int
	}{
		"no allow":        {nil, "v1.0.0", "v1.1.0", 1},
		"exact pair":      {allow("v1.0.0", "v1.1.0"), "v1.0.0", "v1.1.0", 0},
		"a mismatch":      {allow("v1.0.0", "v1.1.0"), "v0.9.0", "v1.1.0", 1},
		"b mismatch":      {allow("v1.0.0", "v1.1.0"), "v1.0.0", "v1.2.0", 1},
		"reversed":        {allow("v1.0.0", "v1.1.0"), "v1.1.0", "v1.0.0", 1},
		"other module":    {[]AllowedRequire{{Path: "github.com/c/d", AVersion: "v1.0.0", BVersion: "v1.1.0"}}, "v1.0.0", "v1.1.0", 1},
		"allow, no drift": {allow("v1.0.0", "v1.1.0"), "v1.0.0", "v1.0.0", 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			opts := DefaultDiffOpts()
			opts.AllowRequire = test.allowed
			diff, allowed, _, _, err := DiffModFiles(src(test.a), src(test.b), opts)
			require.NoError(t, err)
			require.Len(t, diff, test.diffs)
			if test.allowed != nil && test.diffs == 0 && test.a != test.b {
				require.Equal(t, test.allowed, allowed)
			} else {
				require.Empty(t, allowed)
			}
		})
	}
}
