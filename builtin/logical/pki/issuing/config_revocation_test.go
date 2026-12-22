// Copyright IBM Corp. 2016, 2025
// SPDX-License-Identifier: BUSL-1.1

package issuing

import (
	"fmt"
	"maps"
	"testing"
)

func TestPruneIssuerReferences(t *testing.T) {
	cfg := InternalCRLConfigEntry{IssuerIDCRLMap: map[IssuerID]CrlID{
		"current": "shared", "deleted": "shared", "removed": "orphan",
		"disabled": "retained",
	}}
	got := cfg.PruneIssuerReferences([]IssuerID{"current", "disabled", "unmapped"})
	if !maps.Equal(got, map[CrlID]struct{}{"shared": {}, "retained": {}}) {
		t.Fatalf("unexpected referenced CRLs: %v", got)
	}
	if !maps.Equal(cfg.IssuerIDCRLMap, map[IssuerID]CrlID{"current": "shared", "disabled": "retained"}) {
		t.Fatalf("unexpected issuer mappings: %v", cfg.IssuerIDCRLMap)
	}
	if got := cfg.PruneIssuerReferences(nil); len(got) != 0 || len(cfg.IssuerIDCRLMap) != 0 {
		t.Fatalf("expected all references to be removed: %v, %v", got, cfg.IssuerIDCRLMap)
	}
}

func BenchmarkPruneIssuerReferences(b *testing.B) {
	for _, n := range []int{1, 16, 128, 512} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			cfg := InternalCRLConfigEntry{IssuerIDCRLMap: make(map[IssuerID]CrlID, n)}
			ids := make([]IssuerID, n)
			for i := range ids {
				ids[i] = IssuerID(fmt.Sprint(i))
				cfg.IssuerIDCRLMap[ids[i]] = CrlID(ids[i])
			}
			b.ReportAllocs()
			for b.Loop() {
				if len(cfg.PruneIssuerReferences(ids)) != n {
					b.Fatal("lost a referenced CRL")
				}
			}
		})
	}
}
