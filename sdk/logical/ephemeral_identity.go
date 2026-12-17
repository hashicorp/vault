// Copyright IBM Corp. 2016, 2026
// SPDX-License-Identifier: MPL-2.0

package logical

import (
	"errors"
	"fmt"
)

const (
	// EphemeralIdentityContextVersion1 is the first supported context format.
	EphemeralIdentityContextVersion1 = 1
	// EphemeralIdentitySourceOAuthProfile identifies an OAuth profile source.
	EphemeralIdentitySourceOAuthProfile = "oauth_profile"
)

var (
	// ErrEphemeralIdentityInvalid identifies invalid ephemeral identity inputs.
	ErrEphemeralIdentityInvalid = errors.New("invalid ephemeral identity context")
	// ErrEphemeralIdentityConflict identifies entries with both identity representations.
	ErrEphemeralIdentityConflict = errors.New("ephemeral identity conflicts with entity ID")
)

// EphemeralIdentityContext carries identity inputs used for ephemeral identity resolution.
type EphemeralIdentityContext struct {
	// Version identifies the format of this context; currently, only version 1 is supported.
	Version int `json:"version" mapstructure:"version" structs:"version" sentinel:""`
	// SourceID identifies the source that issued the subject and must not be empty.
	SourceID string `json:"source_id" mapstructure:"source_id" structs:"source_id" sentinel:""`
	// SourceType identifies the kind of source; currently, only OAuth profiles are supported.
	SourceType string `json:"source_type" mapstructure:"source_type" structs:"source_type" sentinel:""`
	// Subject is the non-empty subject identifier issued by the source.
	Subject string `json:"subject" mapstructure:"subject" structs:"subject" sentinel:""`
	// Groups contains optional external group names; entries must not be empty.
	Groups []string `json:"groups" mapstructure:"groups" structs:"groups" sentinel:""`
	// Metadata contains optional source-specific values keyed by non-empty names.
	Metadata map[string]string `json:"metadata" mapstructure:"metadata" structs:"metadata" sentinel:""`
}

// Validate rejects a nil receiver and checks the supported version, source, and
// required identity inputs.
func (c *EphemeralIdentityContext) Validate() error {
	invalid := func(field, reason string) error {
		return fmt.Errorf("%w: %s %s", ErrEphemeralIdentityInvalid, field, reason)
	}
	if c == nil {
		return invalid("context", "must not be nil")
	}
	switch {
	case c.Version != EphemeralIdentityContextVersion1:
		return invalid("version", "is unsupported")
	case c.SourceType != EphemeralIdentitySourceOAuthProfile:
		return invalid("source_type", "is unsupported")
	case len(c.SourceID) == 0:
		return invalid("source_id", "must not be empty")
	case len(c.Subject) == 0:
		return invalid("subject", "must not be empty")
	}
	for _, group := range c.Groups {
		if len(group) == 0 {
			return invalid("groups", "must not contain empty values")
		}
	}
	for key := range c.Metadata {
		if len(key) == 0 {
			return invalid("metadata", "contains an empty key")
		}
	}
	return nil
}
