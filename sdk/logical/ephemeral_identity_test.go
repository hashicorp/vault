// Copyright IBM Corp. 2016, 2026
// SPDX-License-Identifier: MPL-2.0

package logical

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestEphemeralIdentityContext_Validate verifies accepted contexts and rejects malformed inputs.
func TestEphemeralIdentityContext_Validate(t *testing.T) {
	t.Parallel()
	valid := func() EphemeralIdentityContext {
		return EphemeralIdentityContext{Version: EphemeralIdentityContextVersion1, SourceID: "source", SourceType: EphemeralIdentitySourceOAuthProfile, Subject: "private-subject"}
	}
	for _, tc := range []struct {
		name string
		edit func(*EphemeralIdentityContext)
		want bool
	}{
		{name: "minimal"},
		{name: "empty slices and map", edit: func(c *EphemeralIdentityContext) { c.Groups = []string{}; c.Metadata = map[string]string{} }},
		{name: "version zero", edit: func(c *EphemeralIdentityContext) { c.Version = 0 }, want: true},
		{name: "version unsupported", edit: func(c *EphemeralIdentityContext) { c.Version = 2 }, want: true},
		{name: "source type empty", edit: func(c *EphemeralIdentityContext) { c.SourceType = "" }, want: true},
		{name: "source type unknown", edit: func(c *EphemeralIdentityContext) { c.SourceType = "unknown" }, want: true},
		{name: "source id empty", edit: func(c *EphemeralIdentityContext) { c.SourceID = "" }, want: true},
		{name: "subject empty", edit: func(c *EphemeralIdentityContext) { c.Subject = "" }, want: true},
		{name: "empty group", edit: func(c *EphemeralIdentityContext) { c.Groups = []string{""} }, want: true},
		{name: "empty metadata key", edit: func(c *EphemeralIdentityContext) { c.Metadata = map[string]string{"": "v"} }, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := valid()
			if tc.edit != nil {
				tc.edit(&c)
			}
			err := c.Validate()
			if tc.want {
				require.Error(t, err, "invalid context must fail closed")
			} else {
				require.NoError(t, err, "valid context must pass")
			}
		})
	}
	t.Run("nil receiver", func(t *testing.T) {
		t.Parallel()
		var c *EphemeralIdentityContext
		require.ErrorIs(t, c.Validate(), ErrEphemeralIdentityInvalid)
	})
}

// TestEphemeralIdentityContext_ValidationErrorsDoNotExposeSubject verifies validation errors never disclose the subject.
func TestEphemeralIdentityContext_ValidationErrorsDoNotExposeSubject(t *testing.T) {
	t.Parallel()
	c := EphemeralIdentityContext{Version: 99, SourceID: "source", SourceType: EphemeralIdentitySourceOAuthProfile, Subject: "sensitive-subject"}
	err := c.Validate()
	require.Error(t, err)
	require.NotContains(t, err.Error(), c.Subject)
}

// TestTokenEntry_ValidateIdentity verifies representation exclusivity while preserving legacy entries.
func TestTokenEntry_ValidateIdentity(t *testing.T) {
	t.Parallel()
	context := &EphemeralIdentityContext{Version: 1, SourceID: "source", SourceType: EphemeralIdentitySourceOAuthProfile, Subject: "subject"}
	for _, tc := range []struct {
		name     string
		entry    TokenEntry
		conflict bool
	}{{name: "neither"}, {name: "entity only", entry: TokenEntry{EntityID: "entity"}}, {name: "context only", entry: TokenEntry{EphemeralIdentity: context}}, {name: "both", entry: TokenEntry{EntityID: "entity", EphemeralIdentity: context}, conflict: true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := tc.entry.ValidateIdentity()
			if tc.conflict {
				require.ErrorIs(t, err, ErrEphemeralIdentityConflict)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

// TestTokenEntry_EphemeralIdentityRoundTrips verifies token-entry serialization preserves identity context for later resolution.
func TestTokenEntry_EphemeralIdentityRoundTrips(t *testing.T) {
	t.Parallel()
	entry := TokenEntry{EphemeralIdentity: &EphemeralIdentityContext{
		Version:    EphemeralIdentityContextVersion1,
		SourceID:   "source",
		SourceType: EphemeralIdentitySourceOAuthProfile,
		Subject:    "subject",
		Groups:     []string{"group-a"},
		Metadata:   map[string]string{"tenant": "example"},
	}}
	encoded, err := json.Marshal(entry)
	require.NoError(t, err)
	require.Contains(t, string(encoded), `"ephemeral_identity"`)

	var got TokenEntry
	require.NoError(t, json.Unmarshal(encoded, &got))
	require.Equal(t, entry.EphemeralIdentity, got.EphemeralIdentity)

	var legacy TokenEntry
	require.NoError(t, json.Unmarshal([]byte(`{"entity_id":"legacy"}`), &legacy))
	require.Nil(t, legacy.EphemeralIdentity)
}
