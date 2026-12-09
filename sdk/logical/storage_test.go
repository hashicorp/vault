// Copyright IBM Corp. 2016, 2025
// SPDX-License-Identifier: MPL-2.0

package logical

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/go-test/deep"
)

var keyList = []string{
	"a",
	"b",
	"d",
	"foo",
	"foo42",
	"foo/a/b/c",
	"c/d/e/f/g",
}

func TestScanView(t *testing.T) {
	s := prepKeyStorage(t)

	keys := make([]string, 0)
	err := ScanView(context.Background(), s, func(path string) {
		keys = append(keys, path)
	})
	if err != nil {
		t.Fatal(err)
	}

	if diff := deep.Equal(keys, keyList); diff != nil {
		t.Fatal(diff)
	}
}

func TestScanView_CancelContext(t *testing.T) {
	s := prepKeyStorage(t)

	ctx, cancelCtx := context.WithCancel(context.Background())
	var i int
	err := ScanView(ctx, s, func(path string) {
		cancelCtx()
		i++
	})

	if err == nil {
		t.Error("Want context cancel err, got none")
	}
	if i != 1 {
		t.Errorf("Want i==1, got %d", i)
	}
}

func TestCollectKeys(t *testing.T) {
	s := prepKeyStorage(t)

	keys, err := CollectKeys(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}

	if diff := deep.Equal(keys, keyList); diff != nil {
		t.Fatal(diff)
	}
}

func TestCollectKeysPrefix(t *testing.T) {
	s := prepKeyStorage(t)

	keys, err := CollectKeysWithPrefix(context.Background(), s, "foo")
	if err != nil {
		t.Fatal(err)
	}

	exp := []string{
		"foo",
		"foo42",
		"foo/a/b/c",
	}

	if diff := deep.Equal(keys, exp); diff != nil {
		t.Fatal(diff)
	}
}

func prepKeyStorage(t *testing.T) Storage {
	t.Helper()
	s := &InmemStorage{}

	for _, key := range keyList {
		if err := s.Put(context.Background(), &StorageEntry{
			Key:      key,
			Value:    nil,
			SealWrap: false,
		}); err != nil {
			t.Fatal(err)
		}
	}

	return s
}

type prefixRecordingStorage struct {
	*InmemStorage
	listed     []string
	failPrefix string
	failErr    error
	onList     func(string)
}

func (s *prefixRecordingStorage) List(ctx context.Context, prefix string) ([]string, error) {
	s.listed = append(s.listed, prefix)
	if s.failErr != nil && prefix == s.failPrefix {
		return nil, s.failErr
	}
	keys, err := s.InmemStorage.List(ctx, prefix)
	if s.onList != nil {
		s.onList(prefix)
	}
	return keys, err
}

func TestCollectKeysWithPrefixScopedTraversal(t *testing.T) {
	for _, unrelatedCount := range []int{0, 100} {
		t.Run(fmt.Sprintf("unrelated directories %d", unrelatedCount), func(t *testing.T) {
			s := &prefixRecordingStorage{InmemStorage: &InmemStorage{}}
			ctx := context.Background()
			for _, key := range []string{"password_policy/plain", "password_policy/team/nested", "password_policy/team/"} {
				if err := s.Put(ctx, &StorageEntry{Key: key}); err != nil {
					t.Fatal(err)
				}
			}
			for i := 0; i < unrelatedCount; i++ {
				if err := s.Put(ctx, &StorageEntry{Key: fmt.Sprintf("expire/id/auth/mount%d/lease", i)}); err != nil {
					t.Fatal(err)
				}
			}
			keys, err := CollectKeysWithPrefix(ctx, s, "password_policy/")
			if err != nil {
				t.Fatal(err)
			}
			expected := []string{"password_policy/plain", "password_policy/team/", "password_policy/team/nested"}
			slices.Sort(keys)
			if diff := deep.Equal(keys, expected); diff != nil {
				t.Fatal(diff)
			}
			if diff := deep.Equal(s.listed, []string{"password_policy/", "password_policy/team/"}); diff != nil {
				t.Fatalf("unnecessary storage traversal: %v", diff)
			}
		})
	}
}

func TestCollectKeysWithPrefixCompatibility(t *testing.T) {
	allKeys := []string{
		"a", "foo", "foo42", "foo/a", "foo/b/c", "foobar/x", "fop/z",
		"password_policy/plain", "password_policy/team/nested", "password_policy/team/",
		"password_policy/team../dot", "password_policy//double", "password_policy/naïve",
		"password_policy_backup/foreign", "expire/id/auth/a/lease",
	}
	tests := []struct {
		prefix string
		want   []string
	}{
		{"", allKeys},
		{"a", []string{"a"}},
		{"foo", []string{"foo", "foo42", "foo/a", "foo/b/c", "foobar/x"}},
		{"foo/", []string{"foo/a", "foo/b/c"}},
		{"foo/b", []string{"foo/b/c"}},
		{"foo/b/", []string{"foo/b/c"}},
		{"foo/b/c", []string{"foo/b/c"}},
		{"foo4", []string{"foo42"}},
		{"foobar", []string{"foobar/x"}},
		{"password_policy/", []string{"password_policy/plain", "password_policy/team/nested", "password_policy/team/", "password_policy/team../dot", "password_policy//double", "password_policy/naïve"}},
		{"password_policy/team", []string{"password_policy/team/nested", "password_policy/team/", "password_policy/team../dot"}},
		{"password_policy/team/", []string{"password_policy/team/nested", "password_policy/team/"}},
		{"password_policy/team.", []string{"password_policy/team../dot"}},
		{"password_policy//", []string{"password_policy//double"}},
		{"password_policy/na", []string{"password_policy/naïve"}},
		{"missing", nil},
		{"missing/", nil},
		{"foo/missing", nil},
	}
	for _, tc := range tests {
		t.Run(tc.prefix, func(t *testing.T) {
			s := &InmemStorage{}
			for _, key := range allKeys {
				if err := s.Put(context.Background(), &StorageEntry{Key: key}); err != nil {
					t.Fatal(err)
				}
			}
			got, err := CollectKeysWithPrefix(context.Background(), s, tc.prefix)
			if err != nil {
				t.Fatal(err)
			}
			slices.Sort(got)
			want := slices.Clone(tc.want)
			slices.Sort(want)
			if diff := deep.Equal(got, want); diff != nil {
				t.Fatal(diff)
			}
		})
	}
}

func TestCollectKeysWithPrefixErrors(t *testing.T) {
	for _, tc := range []struct {
		name, failPrefix string
		wantError        bool
	}{
		{"unrelated subtree", "expire/", false},
		{"policy root", "password_policy/", true},
		{"nested policy", "password_policy/team/", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listErr := errors.New("storage unavailable")
			s := &prefixRecordingStorage{InmemStorage: &InmemStorage{}, failPrefix: tc.failPrefix, failErr: listErr}
			for _, key := range []string{"expire/id/lease", "password_policy/team/nested"} {
				if err := s.Put(context.Background(), &StorageEntry{Key: key}); err != nil {
					t.Fatal(err)
				}
			}
			keys, err := CollectKeysWithPrefix(context.Background(), s, "password_policy/")
			if tc.wantError {
				if !errors.Is(err, listErr) || !strings.Contains(err.Error(), fmt.Sprintf("list failed at path %q", tc.failPrefix)) {
					t.Fatalf("expected wrapped storage error at %q, got %v", tc.failPrefix, err)
				}
				if keys != nil {
					t.Fatalf("partial keys returned with error: %v", keys)
				}
			} else if err != nil || !slices.Equal(keys, []string{"password_policy/team/nested"}) {
				t.Fatalf("unrelated storage failure affected policy listing: keys=%v error=%v", keys, err)
			}
		})
	}
}

func TestCollectKeysWithPrefixCancellation(t *testing.T) {
	for _, cancelAt := range []string{"before scan", "password_policy/", "password_policy/team/"} {
		t.Run(cancelAt, func(t *testing.T) {
			s := &prefixRecordingStorage{InmemStorage: &InmemStorage{}}
			for _, key := range []string{"password_policy/plain", "password_policy/team/nested"} {
				if err := s.Put(context.Background(), &StorageEntry{Key: key}); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if cancelAt == "before scan" {
				cancel()
			} else {
				s.onList = func(prefix string) {
					if prefix == cancelAt {
						cancel()
					}
				}
			}
			keys, err := CollectKeysWithPrefix(ctx, s, "password_policy/")
			if !errors.Is(err, context.Canceled) || keys != nil {
				t.Fatalf("canceled scan returned keys=%v error=%v", keys, err)
			}
		})
	}
}

func TestCollectKeysWithPrefixStorageViewCompatibility(t *testing.T) {
	for _, prefix := range []string{"missing../", "password_policy/missing../", "password_policy/../"} {
		t.Run(prefix, func(t *testing.T) {
			view := NewStorageView(&InmemStorage{}, "root/")
			if err := view.Put(context.Background(), &StorageEntry{Key: "password_policy/plain"}); err != nil {
				t.Fatal(err)
			}
			keys, err := CollectKeysWithPrefix(context.Background(), view, prefix)
			if err != nil || len(keys) != 0 {
				t.Fatalf("nonmatching raw prefix returned keys=%v error=%v", keys, err)
			}
		})
	}
}

func TestCollectKeysWithPrefixCancellationEmptyResult(t *testing.T) {
	for _, populated := range []bool{false, true} {
		t.Run(fmt.Sprintf("unrelated storage populated %t", populated), func(t *testing.T) {
			s := &prefixRecordingStorage{InmemStorage: &InmemStorage{}}
			if populated {
				if err := s.Put(context.Background(), &StorageEntry{Key: "expire/id/lease"}); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			s.onList = func(string) { cancel() }
			keys, err := CollectKeysWithPrefix(ctx, s, "password_policy/")
			if !errors.Is(err, context.Canceled) || keys != nil {
				t.Fatalf("cancellation during empty list returned keys=%v error=%v", keys, err)
			}
		})
	}
}
