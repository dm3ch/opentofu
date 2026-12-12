// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package getmodules

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTree(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPackageHash(t *testing.T) {
	base := map[string]string{"main.tf": "x", "sub/a.tf": "y"}

	a, b, c, d := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	writeTree(t, a, base)
	writeTree(t, b, base)
	writeTree(t, b, map[string]string{".git/HEAD": "ref: x", ".git/objects/pack/p": "123", ".hg/store": "z"})
	writeTree(t, c, base)
	writeTree(t, c, map[string]string{"sub/.git/config": "nested .git is content"})
	writeTree(t, d, map[string]string{"main.tf": "x", "sub/a.tf": "CHANGED"})

	ha, err := PackageHash(a)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(ha, "h1:") {
		t.Fatalf("want h1: prefix, got %q", ha)
	}
	if hb, _ := PackageHash(b); hb != ha {
		t.Errorf("top-level .git/.hg must not affect the hash: %s != %s", hb, ha)
	}
	if hc, _ := PackageHash(c); hc == ha {
		t.Errorf("only top-level VCS dirs are excluded; nested .git content must count")
	}
	if hd, _ := PackageHash(d); hd == ha {
		t.Errorf("changed file content must change the hash")
	}
}
