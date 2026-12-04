// Copyright IBM Corp. 2026
// SPDX-License-Identifier: BUSL-1.1

package golang

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"
)

// AllowedRequire is an explicitly permitted require version drift. It only
// matches when the module has AVersion on the A side and BVersion on the B side.
type AllowedRequire struct {
	Path     string `json:"path"`
	AVersion string `json:"a_version"`
	BVersion string `json:"b_version"`
}

// String returns the "path:a-version:b-version" form accepted by ParseAllowedRequire.
func (a AllowedRequire) String() string {
	return a.Path + ":" + a.AVersion + ":" + a.BVersion
}

// ParseAllowedRequire parses a "path:a-version:b-version" value.
func ParseAllowedRequire(s string) (AllowedRequire, error) {
	parts := strings.Split(s, ":")
	if len(parts) != 3 {
		return AllowedRequire{}, fmt.Errorf("invalid allowed require %q: expected module-path:a-version:b-version", s)
	}

	allowed := AllowedRequire{Path: parts[0], AVersion: parts[1], BVersion: parts[2]}
	if err := module.CheckPath(allowed.Path); err != nil {
		return AllowedRequire{}, fmt.Errorf("invalid allowed require %q: %w", s, err)
	}
	for side, v := range map[string]string{"a": allowed.AVersion, "b": allowed.BVersion} {
		if !semver.IsValid(v) {
			return AllowedRequire{}, fmt.Errorf("invalid allowed require %q: %s version %q is not a valid semantic version", s, side, v)
		}
	}

	return allowed, nil
}

// ParseAllowedRequires parses every value and rejects conflicting entries for
// the same module path. Identical duplicates are collapsed.
func ParseAllowedRequires(values []string) ([]AllowedRequire, error) {
	var allowed []AllowedRequire
	var errs []error
	for _, v := range values {
		a, err := ParseAllowedRequire(v)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if i := slices.IndexFunc(allowed, func(o AllowedRequire) bool { return o.Path == a.Path }); i >= 0 {
			if allowed[i] != a {
				errs = append(errs, fmt.Errorf("conflicting allowed requires for %s: %s and %s", a.Path, allowed[i], a))
			}
			continue
		}
		allowed = append(allowed, a)
	}

	return allowed, errors.Join(errs...)
}
