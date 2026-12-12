// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package initwd

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/opentofu/opentofu/internal/configs"
	"github.com/opentofu/opentofu/internal/configs/configload"
	"github.com/opentofu/opentofu/internal/depsfile"
	"github.com/opentofu/opentofu/internal/getmodules"
	"github.com/opentofu/opentofu/internal/registry"
	"github.com/opentofu/opentofu/internal/registry/response"
	"github.com/opentofu/opentofu/internal/registry/test"
	"github.com/opentofu/opentofu/internal/tfdiags"
)

const lockTestSource = "example.com/acme/net/aws"

// fakeModuleRegistry is a minimal, hermetic module registry for a single
// module, acme/net/aws. By default it hosts each version as a zip archive
// itself ("direct" installation); a version listed in dirs is instead
// delegated to a local directory through a file:// source address
// ("indirect" installation, which goes through go-getter).
type fakeModuleRegistry struct {
	srv *httptest.Server

	mu       sync.Mutex
	versions []string
	files    map[string]map[string]string // version -> file name -> content
	dirs     map[string]string            // version -> local directory
	listHits int
	dlHits   int
}

func newFakeModuleRegistry(t *testing.T) *fakeModuleRegistry {
	t.Helper()
	r := &fakeModuleRegistry{
		files: map[string]map[string]string{},
		dirs:  map[string]string{},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/modules/acme/net/aws/versions", func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.listHits++
		pv := &response.ModuleProviderVersions{Source: "acme/net/aws"}
		for _, v := range r.versions {
			pv.Versions = append(pv.Versions, &response.ModuleVersion{Version: v})
		}
		_ = json.NewEncoder(w).Encode(response.ModuleVersions{Modules: []*response.ModuleProviderVersions{pv}})
	})
	mux.HandleFunc("/v1/modules/acme/net/aws/", func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		defer r.mu.Unlock()
		v := strings.TrimSuffix(strings.TrimPrefix(req.URL.Path, "/v1/modules/acme/net/aws/"), "/download")
		r.dlHits++
		if dir, ok := r.dirs[v]; ok {
			_ = json.NewEncoder(w).Encode(map[string]any{"location": "file://" + dir})
			return
		}
		if _, ok := r.files[v]; !ok {
			http.NotFound(w, req)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"location": "/pkgs/" + v + ".zip", "use_registry_credentials": false})
	})
	mux.HandleFunc("/pkgs/", func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		defer r.mu.Unlock()
		v := strings.TrimSuffix(strings.TrimPrefix(req.URL.Path, "/pkgs/"), ".zip")
		files, ok := r.files[v]
		if !ok {
			http.NotFound(w, req)
			return
		}
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		for name, content := range files {
			f, _ := zw.Create(name)
			_, _ = f.Write([]byte(content))
		}
		_ = zw.Close()
		_, _ = w.Write(buf.Bytes())
	})
	r.srv = httptest.NewServer(mux)
	t.Cleanup(r.srv.Close)
	return r
}

// publish makes a version available as a registry-hosted archive.
func (r *fakeModuleRegistry) publish(version, content string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.files[version]; !ok {
		r.versions = append(r.versions, version)
	}
	r.files[version] = map[string]string{"main.tf": fmt.Sprintf("output \"o\" {\n  value = %q\n}\n", content)}
}

// publishDir makes a version available through a delegated file:// address.
func (r *fakeModuleRegistry) publishDir(version, dir string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.versions = append(r.versions, version)
	r.dirs[version] = dir
}

func (r *fakeModuleRegistry) hits() (list, download int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.listHits, r.dlHits
}

// lockHarness runs the module installer the way separate "tofu init"
// processes would: each run gets a new installer and package fetcher.
type lockHarness struct {
	t     *testing.T
	dir   string
	reg   *fakeModuleRegistry
	locks *depsfile.Locks
}

func newLockHarness(t *testing.T, config string) *lockHarness {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	h := &lockHarness{t: t, dir: dir, reg: newFakeModuleRegistry(t), locks: depsfile.NewLocks()}
	h.writeConfig(config)
	return h
}

func (h *lockHarness) writeConfig(body string) {
	h.t.Helper()
	if err := os.WriteFile(filepath.Join(h.dir, "main.tf"), []byte(body), 0o644); err != nil {
		h.t.Fatal(err)
	}
}

// cleanCheckout forgets everything that "tofu init" installed.
func (h *lockHarness) cleanCheckout() {
	h.t.Helper()
	if err := os.RemoveAll(filepath.Join(h.dir, ".terraform")); err != nil {
		h.t.Fatal(err)
	}
}

func (h *lockHarness) modulePath(key string) string {
	return filepath.Join(h.dir, ".terraform", "modules", key)
}

// run installs modules once. If useLocks is false the installer behaves as
// it does without module locking.
func (h *lockHarness) run(useLocks, readOnly, upgrade bool) tfdiags.Diagnostics {
	h.t.Helper()
	if err := os.MkdirAll(filepath.Join(h.dir, ".terraform", "modules"), 0o755); err != nil {
		h.t.Fatal(err)
	}
	loader := configload.NewLoaderForTests(h.t, false)
	inst := NewModuleInstaller(
		filepath.Join(h.dir, ".terraform", "modules"),
		loader,
		registry.NewClient(h.t.Context(), test.Disco(h.reg.srv), nil),
		getmodules.NewPackageFetcher(h.t.Context(), nil),
	)
	if useLocks {
		inst.SetLocks(h.locks, readOnly)
	}
	_, diags := inst.InstallModules(h.t.Context(), h.dir, "tests", upgrade, false, nil, configs.RootModuleCallForTesting())
	return diags
}

func (h *lockHarness) mustRun(useLocks, readOnly, upgrade bool) {
	h.t.Helper()
	if diags := h.run(useLocks, readOnly, upgrade); diags.HasErrors() {
		h.t.Fatalf("unexpected errors: %s", diags.Err())
	}
}

func (h *lockHarness) wantError(diags tfdiags.Diagnostics, summary string) {
	h.t.Helper()
	for _, d := range diags {
		if d.Severity() == tfdiags.Error && d.Description().Summary == summary {
			return
		}
	}
	h.t.Fatalf("want error %q, got: %v", summary, diags.ErrWithWarnings())
}

func (h *lockHarness) entry(key string) *depsfile.ModuleLock {
	h.t.Helper()
	e := h.locks.Module(key)
	if e == nil {
		h.t.Fatalf("no lock entry for module %q; have %v", key, keysOf(h.locks))
	}
	return e
}

func keysOf(l *depsfile.Locks) []string {
	var ks []string
	for k := range l.AllModules() {
		ks = append(ks, k)
	}
	return ks
}

const netConfig = `
module "net" {
  source  = "example.com/acme/net/aws"
  version = "~> 1.0"
}
`

func TestModuleLocks_recordThenReuseWithoutListingVersions(t *testing.T) {
	h := newLockHarness(t, netConfig)
	h.reg.publish("1.0.0", "one")
	h.reg.publish("1.1.0", "one-one")

	// First install records the newest matching version and a hash.
	h.mustRun(true, false, false)
	e := h.entry("net")
	if e.Version != "1.1.0" || e.Source != lockTestSource || e.Constraints != "~> 1.0" {
		t.Fatalf("unexpected entry: %#v", e)
	}
	if len(e.Hashes) != 1 || !strings.HasPrefix(string(e.Hashes[0]), "h1:") {
		t.Fatalf("want one h1 hash, got %v", e.Hashes)
	}
	before := h.locks.DeepCopy()

	// A newer matching version appears, and the checkout is clean.
	h.reg.publish("1.2.0", "one-two")
	h.cleanCheckout()
	list0, _ := h.reg.hits()
	h.mustRun(true, true, false) // read-only: nothing may change
	list1, _ := h.reg.hits()

	if got := h.entry("net").Version; got != "1.1.0" {
		t.Errorf("locked version must stay sticky, got %s", got)
	}
	if !h.locks.Equal(before) {
		t.Errorf("lock changed on a plain reinstall")
	}
	if list1 != list0 {
		t.Errorf("registry version list must not be requested when a lock entry is usable (%d -> %d requests)", list0, list1)
	}
	if _, err := os.Stat(h.modulePath("net")); err != nil {
		t.Errorf("module not reinstalled: %s", err)
	}

	// Without locking, the same clean checkout drifts to the newest version.
	h.cleanCheckout()
	h.mustRun(false, false, false)
	// ...and -upgrade with locking moves the lock.
	h.cleanCheckout()
	h.mustRun(true, false, true)
	if got := h.entry("net").Version; got != "1.2.0" {
		t.Errorf("-upgrade must select the newest version, got %s", got)
	}
}

func TestModuleLocks_changedPackageContentIsRejected(t *testing.T) {
	h := newLockHarness(t, netConfig)
	h.reg.publish("1.0.0", "original")
	h.mustRun(true, false, false)
	locked := h.entry("net").Hashes[0]

	// The registry now serves different bytes for the same version.
	h.reg.publish("1.0.0", "tampered")
	h.cleanCheckout()
	diags := h.run(true, false, false)
	h.wantError(diags, "Module package does not match the dependency lock file")
	if _, err := os.Stat(h.modulePath("net")); !os.IsNotExist(err) {
		t.Errorf("mismatching package must be removed, stat err = %v", err)
	}
	if h.entry("net").Hashes[0] != locked {
		t.Errorf("a failed install must not change the lock")
	}

	// -upgrade is the explicit way to accept the new content.
	h.mustRun(true, false, true)
	if h.entry("net").Hashes[0] == locked {
		t.Errorf("-upgrade must record the new hash")
	}
}

func TestModuleLocks_readOnly(t *testing.T) {
	h := newLockHarness(t, netConfig)
	h.reg.publish("1.0.0", "one")

	// No entry: read-only mode refuses to record one.
	diags := h.run(true, true, false)
	h.wantError(diags, "Module dependency lock file is read-only")
	if h.locks.Module("net") != nil {
		t.Errorf("read-only run must not add entries")
	}

	// Record normally, then read-only runs succeed.
	h.cleanCheckout()
	h.mustRun(true, false, false)
	h.cleanCheckout()
	h.mustRun(true, true, false)

	// A constraint the locked version no longer satisfies would change the
	// lock, which read-only mode must refuse.
	h.reg.publish("2.0.0", "two")
	h.writeConfig(strings.Replace(netConfig, "~> 1.0", "~> 2.0", 1))
	h.cleanCheckout()
	diags = h.run(true, true, false)
	h.wantError(diags, "Module dependency lock file is read-only")
	if h.entry("net").Version != "1.0.0" {
		t.Errorf("read-only run must not move the lock")
	}
}

func TestModuleLocks_constraintChangeReselects(t *testing.T) {
	h := newLockHarness(t, netConfig)
	h.reg.publish("1.0.0", "one")
	h.reg.publish("2.0.0", "two")
	h.mustRun(true, false, false)

	// A constraint that still allows the locked version keeps it...
	h.reg.publish("1.5.0", "one-five")
	h.writeConfig(strings.Replace(netConfig, "~> 1.0", ">= 1.0", 1))
	h.cleanCheckout()
	h.mustRun(true, false, false)
	if got := h.entry("net").Version; got != "1.0.0" {
		t.Errorf("version still satisfying the constraint must stay locked, got %s", got)
	}

	// ...one that excludes it re-selects.
	h.writeConfig(strings.Replace(netConfig, "~> 1.0", "~> 2.0", 1))
	h.cleanCheckout()
	h.mustRun(true, false, false)
	if got := h.entry("net").Version; got != "2.0.0" {
		t.Errorf("want re-selected 2.0.0, got %s", got)
	}
}

func TestModuleLocks_removedModuleCallsArePruned(t *testing.T) {
	h := newLockHarness(t, netConfig+`
module "other" {
  source  = "example.com/acme/net/aws"
  version = "~> 1.0"
}
`)
	h.reg.publish("1.0.0", "one")
	h.mustRun(true, false, false)
	h.entry("net")
	h.entry("other")

	h.writeConfig(netConfig)
	// Read-only mode must not silently drop the entry.
	diags := h.run(true, true, false)
	h.wantError(diags, "Module dependency lock file is read-only")
	h.entry("other")

	h.mustRun(true, false, false)
	if h.locks.Module("other") != nil {
		t.Errorf("entry for removed module call must be pruned")
	}
	h.entry("net")
}

func TestModuleLocks_existingInstallWithoutEntryIsReinstalled(t *testing.T) {
	h := newLockHarness(t, netConfig)
	h.reg.publish("1.0.0", "one")

	// Installed without module locking (as by an older OpenTofu).
	h.mustRun(false, false, false)
	marker := filepath.Join(h.modulePath("net"), "UNTRUSTED")
	if err := os.WriteFile(marker, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	// With locking and no entry, the directory of unknown origin is replaced.
	h.mustRun(true, false, false)
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Errorf("installed module without a lock entry must be re-installed, stat err = %v", err)
	}
	h.entry("net")

	// Once recorded, an intact installation is reused, not downloaded again.
	if err := os.WriteFile(marker, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	_, dl0 := h.reg.hits()
	h.mustRun(true, false, false)
	_, dl1 := h.reg.hits()
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("consistent installation must be reused: %s", err)
	}
	if dl1 != dl0 {
		t.Errorf("no download expected for a consistent installation")
	}
}

func TestModuleLocks_localAndRemoteSourcesAreNotLocked(t *testing.T) {
	h := newLockHarness(t, `
module "local" {
  source = "./child"
}
`)
	if err := os.MkdirAll(filepath.Join(h.dir, "child"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.dir, "child", "main.tf"), []byte("# empty\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	h.mustRun(true, true, false) // read-only must not complain about unlockable calls
	if len(h.locks.AllModules()) != 0 {
		t.Errorf("local modules must not be locked, got %v", keysOf(h.locks))
	}
}

// TestModuleLocks_sharedPackageHashIsIndependentOfInstallOrder covers a
// delegated (file://) package used by two module calls. The second call is
// installed by copying the first with copy.CopyDir, which skips dot files, so
// the two directories differ on disk. Both must still record the hash of the
// package as originally fetched, so that removing the first call later does
// not invalidate the second one's entry.
func TestModuleLocks_sharedPackageHashIsIndependentOfInstallOrder(t *testing.T) {
	h := newLockHarness(t, `
module "a" {
  source  = "example.com/acme/net/aws"
  version = "1.0.0"
}
module "b" {
  source  = "example.com/acme/net/aws"
  version = "1.0.0"
}
`)
	pkg := filepath.Join(t.TempDir(), "pkg")
	if err := os.MkdirAll(pkg, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"main.tf":     "output \"o\" {\n  value = 1\n}\n",
		".hidden":     "dot files are part of the package",
		".dir/inner":  "so are dot directories",
		".git/config": "VCS metadata is excluded from the hash",
	} {
		p := filepath.Join(pkg, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	h.reg.publishDir("1.0.0", pkg)

	h.mustRun(true, false, false)
	a, b := h.entry("a"), h.entry("b")
	if a.Hashes[0] != b.Hashes[0] {
		t.Fatalf("calls into one package must share a hash: %s vs %s", a.Hashes[0], b.Hashes[0])
	}
	// Prove the premise: the second call really is a copy without dot files.
	var withDot, withoutDot int
	for _, key := range []string{"a", "b"} {
		if _, err := os.Stat(filepath.Join(h.modulePath(key), ".hidden")); err == nil {
			withDot++
		} else {
			withoutDot++
		}
	}
	if withDot != 1 || withoutDot != 1 {
		t.Fatalf("test premise broken: want one fetched and one copied directory, got %d/%d", withDot, withoutDot)
	}

	// Drop call "a": now "b" is the first (fetched) call. Its entry must still verify.
	h.writeConfig(`
module "b" {
  source  = "example.com/acme/net/aws"
  version = "1.0.0"
}
`)
	h.cleanCheckout()
	hashB := b.Hashes[0]
	h.mustRun(true, false, false)
	if h.locks.Module("a") != nil {
		t.Errorf("entry for removed call must be pruned")
	}
	if got := h.entry("b").Hashes[0]; got != hashB {
		t.Errorf("entry for b changed after its package became the first fetch: %s -> %s", hashB, got)
	}
}
