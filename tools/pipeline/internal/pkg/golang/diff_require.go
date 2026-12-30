// Copyright IBM Corp. 2016, 2025
// SPDX-License-Identifier: BUSL-1.1

package golang

import (
	"maps"
	"slices"
	"strings"

	"golang.org/x/mod/modfile"
)

// requireOpts are the options for diffing require directives.
type requireOpts struct {
	strict  bool
	exclude []string
	allowed []AllowedRequire
}

// diffRequire diffs the require directives of a and b. It also returns the
// version drifts that were suppressed because opts.allowed permits them.
func diffRequire(a *modfile.File, b *modfile.File, opts requireOpts) ([]*Diff, []AllowedRequire) {
	if (a == nil && b == nil) || (len(a.Require) == 0 && len(b.Require) == 0) {
		return nil, nil
	}

	var diffs []*Diff
	if opts.strict {
		diffs = append(diffRequireFindMissing(a, b, opts.exclude), diffRequireFindMissing(b, a, opts.exclude)...)
	}
	versionDiffsA, allowed := diffRequireFindDifferent(a, b, opts, false)
	versionDiffsB, _ := diffRequireFindDifferent(b, a, opts, true)
	maps.Copy(versionDiffsB, versionDiffsA)

	return slices.DeleteFunc(
		append(diffs, slices.Collect(maps.Values(versionDiffsB))...),
		func(d *Diff) bool { return d == nil },
	), allowed
}

// findRequire returns the require of f with the given module path, or nil.
func findRequire(f *modfile.File, path string) *modfile.Require {
	idx := slices.IndexFunc(f.Require, func(r *modfile.Require) bool {
		return r != nil && r.Mod.Path == path
	})
	if idx < 0 {
		return nil
	}

	return f.Require[idx]
}

func diffRequireFindMissing(a, b *modfile.File, excludeRequire []string) []*Diff {
	diffs := []*Diff{}
	for _, needle := range a.Require {
		if needle == nil {
			continue
		}

		if matchesAnyExcludePattern(excludeRequire, needle.Mod.Path) {
			continue
		}

		if findRequire(b, needle.Mod.Path) != nil {
			// We have a matching require
			continue
		}

		diff := newDiffFromModFiles(a, b, DirectiveRequire)
		if needle.Syntax != nil {
			diff.Diff.A = []string{strings.Join(needle.Syntax.Token, " ")}
		}
		diffs = append(diffs, diff)
	}

	return diffs
}

// diffRequireFindDifferent finds version drifts between a and b. When swapped
// is true a is the B side of the comparison, which matters for allowed drifts.
// Drifts permitted by opts.allowed are returned instead of being diffed.
func diffRequireFindDifferent(a, b *modfile.File, opts requireOpts, swapped bool) (map[string]*Diff, []AllowedRequire) {
	diffs := map[string]*Diff{}
	var allowed []AllowedRequire
	for _, needle := range a.Require {
		if needle == nil {
			continue
		}

		if matchesAnyExcludePattern(opts.exclude, needle.Mod.Path) {
			continue
		}

		hay := findRequire(b, needle.Mod.Path)
		if hay == nil || needle.Mod.Version == hay.Mod.Version {
			continue
		}

		drift := AllowedRequire{Path: needle.Mod.Path, AVersion: needle.Mod.Version, BVersion: hay.Mod.Version}
		if swapped {
			drift.AVersion, drift.BVersion = drift.BVersion, drift.AVersion
		}
		if slices.Contains(opts.allowed, drift) {
			allowed = append(allowed, drift)
			continue
		}

		diff := newDiffFromModFiles(a, b, DirectiveRequire)
		if needle.Syntax != nil {
			diff.Diff.A = []string{strings.Join(needle.Syntax.Token, " ") + "\n"}
		}
		if hay.Syntax != nil {
			diff.Diff.B = []string{strings.Join(hay.Syntax.Token, " ")}
		}
		diffs[needle.Mod.Path] = diff
	}

	return diffs, allowed
}
