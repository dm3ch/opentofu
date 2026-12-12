// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package e2etest

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/opentofu/opentofu/internal/e2e"
)

var moduleLockHashRe = regexp.MustCompile(`h1:[A-Za-z0-9+/]+=`)

// TestModuleLocks runs the real "tofu init" against the public registry and
// checks that registry modules are recorded in the dependency lock file,
// reinstalled from it on a clean checkout, and rejected if the recorded
// checksum does not match.
func TestModuleLocks(t *testing.T) {
	t.Parallel()

	// This reaches out to registry.opentofu.org and github.com.
	skipIfCannotAccessNetwork(t)

	tf := e2e.NewBinary(t, tofuBin, filepath.Join("testdata", "module-locks"))
	moduleDir := filepath.Join(".terraform", "modules", "acctest")

	// readLockedModule returns the text of the module block for "acctest".
	readLockedModule := func(t *testing.T) string {
		t.Helper()
		src, err := tf.ReadFile(".terraform.lock.hcl")
		if err != nil {
			t.Fatalf("no lock file: %s", err)
		}
		start := strings.Index(string(src), `module "acctest" {`)
		if start < 0 {
			t.Fatalf("lock file has no entry for module \"acctest\":\n%s", src)
		}
		return string(src)[start:]
	}

	// Recording on first use.
	stdout, stderr, err := tf.Run("init")
	if err != nil {
		t.Fatalf("unexpected init error: %s\nstderr:\n%s", err, stderr)
	}
	if !strings.Contains(stdout, "OpenTofu has been successfully initialized!") {
		t.Errorf("success message is missing from output:\n%s", stdout)
	}
	recorded := readLockedModule(t)
	// The encoder aligns the "=" signs, so allow for variable spacing.
	for _, want := range []string{
		`source\s+=\s+"registry\.opentofu\.org/hashicorp/module-installer-acctest/aws"`,
		`version\s+=\s+"0\.0\.2"`,
	} {
		if !regexp.MustCompile(want).MatchString(recorded) {
			t.Errorf("lock entry does not match %q:\n%s", want, recorded)
		}
	}
	hash := moduleLockHashRe.FindString(recorded)
	if hash == "" {
		t.Fatalf("lock entry has no h1: hash:\n%s", recorded)
	}

	// A clean checkout reinstalls from the lock file without changing it,
	// even in read-only mode.
	if err := os.RemoveAll(tf.Path(".terraform")); err != nil {
		t.Fatal(err)
	}
	_, stderr, err = tf.Run("init", "-lockfile=readonly")
	if err != nil {
		t.Fatalf("unexpected read-only init error: %s\nstderr:\n%s", err, stderr)
	}
	if again := readLockedModule(t); again != recorded {
		t.Errorf("lock entry changed on a read-only reinstall:\n%s\nwant:\n%s", again, recorded)
	}

	// "tofu get" installs modules in the same way, so it uses the lock too.
	if err := os.RemoveAll(tf.Path(".terraform")); err != nil {
		t.Fatal(err)
	}
	if _, stderr, err = tf.Run("get"); err != nil {
		t.Fatalf("unexpected get error: %s\nstderr:\n%s", err, stderr)
	}
	if again := readLockedModule(t); again != recorded {
		t.Errorf("lock entry changed by \"tofu get\":\n%s\nwant:\n%s", again, recorded)
	}

	// Commands that use the installed modules refuse to run if the lock
	// selects a different version than the one that is installed, such as
	// after pulling a change to the lock file without running "tofu init".
	lockPath := tf.Path(".terraform.lock.hcl")
	src, err := os.ReadFile(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	selectsOther := regexp.MustCompile(`(version\s+=\s+)"0\.0\.2"`).ReplaceAllString(string(src), `${1}"0.0.1"`)
	if err := os.WriteFile(lockPath, []byte(selectsOther), 0o644); err != nil {
		t.Fatal(err)
	}
	_, stderr, err = tf.Run("plan")
	if err == nil {
		t.Fatal("expected plan to fail when the lock selects a different module version")
	}
	for _, want := range []string{"Inconsistent dependency lock file", "module acctest: version 0.0.2 is installed but the lock file selects 0.0.1"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("plan error is missing %q:\n%s", want, stderr)
		}
	}
	if err := os.WriteFile(lockPath, src, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, stderr, err = tf.Run("plan"); err != nil {
		t.Fatalf("plan must work again with the original lock: %s\nstderr:\n%s", err, stderr)
	}

	// A lock entry with a different checksum is rejected, and the package
	// is not left behind.
	tampered := strings.Replace(string(src), hash, "h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=", 1)
	if err := os.WriteFile(lockPath, []byte(tampered), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(tf.Path(".terraform")); err != nil {
		t.Fatal(err)
	}
	_, stderr, err = tf.Run("init")
	if err == nil {
		t.Fatal("expected init to fail on a checksum mismatch")
	}
	if !strings.Contains(stderr, "does not match the dependency lock file") {
		t.Errorf("wrong error:\n%s", stderr)
	}
	if tf.FileExists(moduleDir) {
		t.Errorf("mismatching package must not be left in %s", moduleDir)
	}

	// -upgrade is the explicit way to accept what the registry serves now.
	if _, stderr, err = tf.Run("init", "-upgrade"); err != nil {
		t.Fatalf("unexpected init -upgrade error: %s\nstderr:\n%s", err, stderr)
	}
	if got := moduleLockHashRe.FindString(readLockedModule(t)); got != hash {
		t.Errorf("-upgrade recorded %s; want the original %s", got, hash)
	}
}
