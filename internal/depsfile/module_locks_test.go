// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package depsfile

import (
	"strings"
	"testing"

	"github.com/opentofu/opentofu/internal/getproviders"
)

func TestModuleLocksRoundTrip(t *testing.T) {
	locks := NewLocks()
	locks.SetModule(ModuleLock{
		Key:         "network.flow_logs",
		Source:      "registry.opentofu.org/example/flow-logs/aws",
		Constraints: "~> 2.0",
		Version:     "2.0.3",
		Hashes:      []getproviders.Hash{"h1:b=", "h1:a="},
	})
	locks.SetModule(ModuleLock{Key: "network", Source: "registry.opentofu.org/a/b/c", Version: "1.0.0", Hashes: []getproviders.Hash{"h1:c="}})

	src, diags := SaveLocksToBytes(locks)
	if diags.HasErrors() {
		t.Fatal(diags.Err())
	}
	// Entries are written sorted by key and hashes sorted, so output is stable.
	if i, j := strings.Index(string(src), `module "network"`), strings.Index(string(src), `module "network.flow_logs"`); i < 0 || j < 0 || i > j {
		t.Errorf("module blocks missing or unsorted:\n%s", src)
	}

	got, diags := LoadLocksFromBytes(src, "test.hcl")
	if diags.HasErrors() {
		t.Fatal(diags.Err())
	}
	if !got.ModuleLocksEqual(locks) || !got.Equal(locks) {
		t.Fatalf("round trip mismatch:\n%s", src)
	}
	ml := got.Module("network.flow_logs")
	if ml == nil || ml.Constraints != "~> 2.0" || ml.Version != "2.0.3" || len(ml.Hashes) != 2 || ml.Hashes[0] != "h1:a=" {
		t.Errorf("unexpected decoded lock: %#v", ml)
	}
	if got.Empty() != true {
		// Empty() deliberately keeps its provider-only meaning for the UI.
		t.Errorf("Empty() should remain provider-only")
	}

	// Constraints are informational: changing only them keeps the locks equal.
	other := got.DeepCopy()
	changed := *other.Module("network")
	changed.Constraints = "~> 1.0"
	other.SetModule(changed)
	if !other.Equal(got) {
		t.Errorf("constraints must not affect equality")
	}
	// A different version or hash does.
	changed.Version = "1.0.1"
	other.SetModule(changed)
	if other.Equal(got) {
		t.Errorf("version change must affect equality")
	}
	// DeepCopy must not share the module map.
	cp := got.DeepCopy()
	cp.RemoveModule("network")
	if got.Module("network") == nil {
		t.Errorf("DeepCopy shares module state")
	}
}

func TestModuleLockDuplicateAndInvalid(t *testing.T) {
	_, diags := LoadLocksFromBytes([]byte("module \"a\" {\n source = \"x\"\n version = \"1.0.0\"\n}\nmodule \"a\" {\n source = \"x\"\n version = \"1.0.0\"\n}\n"), "t.hcl")
	if !diags.HasErrors() || !strings.Contains(diags.Err().Error(), "Duplicate module lock") {
		t.Errorf("want duplicate error, got %v", diags.Err())
	}
	_, diags = LoadLocksFromBytes([]byte("module \"a\" {\n source = \"x\"\n version = \"1.0.0\"\n hashes = [\"nonsense\"]\n}\n"), "t.hcl")
	if !diags.HasErrors() {
		t.Errorf("want invalid hash error")
	}
}
