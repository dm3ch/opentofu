// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package depsfile

import (
	"testing"

	"github.com/opentofu/opentofu/internal/getproviders"
)

func TestModuleLocksRoundTrip(t *testing.T) {
	locks := NewLocks()
	locks.SetModule("network.flow_logs", "registry.opentofu.org/example/flow-logs/aws", "~> 2.0", "2.0.3",
		[]getproviders.Hash{"h1:b=", "h1:a=", "h1:b="})
	locks.SetModule("network", "registry.opentofu.org/a/b/c", "", "1.0.0", []getproviders.Hash{"h1:c="})

	src, diags := SaveLocksToBytes(locks)
	if diags.HasErrors() {
		t.Fatal(diags.Err())
	}
	got, diags := LoadLocksFromBytes(src, "test.hcl")
	if diags.HasErrors() {
		t.Fatal(diags.Err())
	}
	if !got.Equal(locks) {
		t.Fatalf("round trip mismatch:\n%s", src)
	}

	lock := got.Module("network.flow_logs")
	if lock == nil || lock.Constraints() != "~> 2.0" || lock.Version() != "2.0.3" {
		t.Fatalf("unexpected decoded lock: %#v", lock)
	}
	// Hashes are a normalized set: sorted and without duplicates.
	if hashes := lock.AllHashes(); len(hashes) != 2 || hashes[0] != "h1:a=" || hashes[1] != "h1:b=" {
		t.Errorf("hashes not normalized: %v", hashes)
	}
	if !lock.ContainsHash("h1:a=") || lock.ContainsHash("h1:z=") {
		t.Errorf("wrong ContainsHash results")
	}
}

func TestModuleLocksEqualityAndCopies(t *testing.T) {
	base := NewLocks()
	base.SetModule("network", "registry.opentofu.org/a/b/c", "~> 1.0", "1.0.0", []getproviders.Hash{"h1:a="})

	t.Run("constraints are informational", func(t *testing.T) {
		other := base.DeepCopy()
		other.SetModule("network", "registry.opentofu.org/a/b/c", "~> 1.1", "1.0.0", []getproviders.Hash{"h1:a="})
		if !other.Equal(base) {
			t.Errorf("a changed version constraint must not make the locks unequal")
		}
	})
	for name, change := range map[string]func(*Locks){
		"version": func(l *Locks) {
			l.SetModule("network", "registry.opentofu.org/a/b/c", "", "1.0.1", []getproviders.Hash{"h1:a="})
		},
		"hash": func(l *Locks) {
			l.SetModule("network", "registry.opentofu.org/a/b/c", "", "1.0.0", []getproviders.Hash{"h1:b="})
		},
		"source": func(l *Locks) {
			l.SetModule("network", "registry.opentofu.org/x/y/z", "", "1.0.0", []getproviders.Hash{"h1:a="})
		},
		"removed": func(l *Locks) { l.RemoveModule("network") },
	} {
		t.Run(name+" matters", func(t *testing.T) {
			other := base.DeepCopy()
			change(other)
			if other.Equal(base) {
				t.Errorf("a changed %s must make the locks unequal", name)
			}
		})
	}
	t.Run("DeepCopy does not share state", func(t *testing.T) {
		cp := base.DeepCopy()
		cp.RemoveModule("network")
		if base.Module("network") == nil {
			t.Errorf("removing a module from the copy removed it from the original")
		}
	})
	t.Run("Empty keeps meaning no providers", func(t *testing.T) {
		// Callers use Empty to decide whether to explain that a lock file is
		// being created for the first time, which is about providers.
		if !base.Empty() {
			t.Errorf("a Locks with only module locks must remain Empty for provider purposes")
		}
	})
}
