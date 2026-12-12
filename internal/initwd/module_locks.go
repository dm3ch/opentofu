// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package initwd

import (
	"fmt"
	"path/filepath"
	"strings"

	version "github.com/hashicorp/go-version"
	"github.com/hashicorp/hcl/v2"

	"github.com/opentofu/opentofu/internal/configs"
	"github.com/opentofu/opentofu/internal/depsfile"
	"github.com/opentofu/opentofu/internal/getproviders"
	"github.com/opentofu/opentofu/internal/modsdir"
	"github.com/opentofu/opentofu/internal/tfdiags"
)

// moduleLocker applies the module locks in the dependency lock file to the
// installation of modules from a module registry.
//
// With a lock entry for a module call, the installer installs exactly the
// locked version and checks the package against the recorded checksums. Without
// one it selects a version as usual and records it, unless the lock file is
// read-only. Only registry modules are locked: local modules are part of the
// configuration itself, and other remote sources have no version to record.
//
// All of the methods can be called on a nil *moduleLocker, which behaves as
// if locking is disabled.
type moduleLocker struct {
	locks    *depsfile.Locks
	readOnly bool

	// upgrade, seen and hashes belong to one InstallModules call.
	upgrade bool
	seen    map[string]struct{}
	hashes  map[string]getproviders.Hash // memoized by package directory
}

// SetLocks enables module dependency locking. The given locks are consulted
// and, unless readOnly is set, updated in place by InstallModules. The caller
// is responsible for saving them. Passing nil disables locking.
func (i *ModuleInstaller) SetLocks(locks *depsfile.Locks, readOnly bool) {
	if locks == nil {
		i.locker = nil
		return
	}
	i.locker = &moduleLocker{locks: locks, readOnly: readOnly}
}

// begin resets the state that belongs to a single InstallModules call.
func (l *moduleLocker) begin(upgrade bool) {
	if l == nil {
		return
	}
	l.upgrade = upgrade
	l.seen = make(map[string]struct{})
	l.hashes = make(map[string]getproviders.Hash)
}

// markSeen notes that the configuration has a registry module call with the
// given key, so that its lock entry is kept.
func (l *moduleLocker) markSeen(key string) {
	if l == nil {
		return
	}
	l.seen[key] = struct{}{}
}

// reinstallReason explains why an already-installed registry module must be
// installed again so that it is locked, or returns "" if the lock entry, the
// configuration and the manifest of installed modules all agree.
//
// A directory with no lock entry is never trusted, because its origin is not
// known and the module may have written into its own directory since it was
// installed, which would give it a checksum that a clean install can't match.
func (l *moduleLocker) reinstallReason(key string, req *configs.ModuleRequest, installed modsdir.Record) string {
	if l == nil {
		return ""
	}
	lock := l.locks.Module(key)
	if lock == nil {
		return "no lock entry"
	}
	if lock.Source() != req.SourceAddr.String() {
		return "source address differs from lock entry"
	}
	v, err := version.NewVersion(lock.Version())
	if err != nil {
		return "lock entry has an invalid version"
	}
	if !req.VersionConstraint.Check(v) {
		return "locked version does not satisfy the version constraint"
	}
	if installed.Version == nil || !installed.Version.Equal(v) {
		return "installed version differs from lock entry"
	}
	return ""
}

// lockedVersion returns the version selected by a lock entry that is valid for
// this call, or nil if the registry should be asked to make a selection.
func (l *moduleLocker) lockedVersion(key string, req *configs.ModuleRequest) *version.Version {
	if l == nil || l.upgrade {
		return nil
	}
	lock := l.locks.Module(key)
	if lock == nil || lock.Source() != req.SourceAddr.String() {
		return nil
	}
	v, err := version.NewVersion(lock.Version())
	if err != nil || !req.VersionConstraint.Check(v) {
		return nil
	}
	return v
}

// packageHash returns the checksum recorded for a module package. See
// moduleHash for what it covers.
func (l *moduleLocker) packageHash(dir string) (getproviders.Hash, error) {
	if h, ok := l.hashes[dir]; ok {
		return h, nil
	}
	h, err := moduleHash(dir)
	if err != nil {
		return "", err
	}
	l.hashes[dir] = h
	return h, nil
}

// moduleHash returns the "h1:" checksum of a module package directory, using
// the same scheme as provider packages.
//
// Top-level .git and .hg are left out. Their content (pack file names, shallow
// state, index timestamps) is not a function of the revision that was
// selected, so including it would make the checksum of an identical commit
// differ between machines.
func moduleHash(dir string) (getproviders.Hash, error) {
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	return getproviders.DirHashV1(dir, func(rel string) bool {
		top, _, _ := strings.Cut(rel, "/")
		return top == ".git" || top == ".hg"
	})
}

// verifyOrRecord checks a freshly installed package against the lock entry
// (when the installation used the entry's selection) or records it in a new one.
//
// packageDir is where the package, as originally fetched, can be hashed.
func (l *moduleLocker) verifyOrRecord(key string, req *configs.ModuleRequest, selected *version.Version, usedLock bool, packageDir string) hcl.Diagnostics {
	if l == nil {
		return nil
	}
	var diags hcl.Diagnostics

	hash, err := l.packageHash(packageDir)
	if err != nil {
		return diags.Append(&hcl.Diagnostic{
			Severity: hcl.DiagError,
			Summary:  "Failed to checksum module package",
			Detail:   fmt.Sprintf("Could not compute a checksum for module %q: %s.", req.Name, err),
			Subject:  req.CallRange.Ptr(),
		})
	}
	existing := l.locks.Module(key)
	constraints := req.VersionConstraint.String()

	if usedLock {
		if !existing.ContainsHash(hash) {
			return diags.Append(&hcl.Diagnostic{
				Severity: hcl.DiagError,
				Summary:  "Module package does not match the dependency lock file",
				Detail: fmt.Sprintf(
					"The package selected for module %q (version %s) has the checksum %q, but the dependency lock file records only %s.\n\nThis can happen if the package was modified upstream after it was locked, for example because a Git tag was moved, or if a registry served different content than before. If you trust the new content, run \"tofu init -upgrade\" to record it.",
					key, selected, hash, quoteHashes(existing.AllHashes()),
				),
				Subject: req.CallRange.Ptr(),
			})
		}
		if existing.Constraints() != constraints && !l.readOnly {
			// Refresh the informational constraints. This alone does not
			// cause the lock file to be rewritten, as for providers.
			l.locks.SetModule(key, existing.Source(), constraints, existing.Version(), append([]getproviders.Hash(nil), existing.AllHashes()...))
		}
		return diags
	}

	if l.readOnly {
		if existing != nil && existing.Version() == selected.String() && existing.ContainsHash(hash) {
			return diags
		}
		return diags.Append(&hcl.Diagnostic{
			Severity: hcl.DiagError,
			Summary:  "Module dependency lock file is read-only",
			Detail:   fmt.Sprintf("Module %q would be recorded as version %s with checksum %q, but the lock file is read-only. To record this selection, run \"tofu init\" without the \"-lockfile=readonly\" flag.", key, selected, hash),
			Subject:  req.CallRange.Ptr(),
		})
	}

	l.locks.SetModule(key, req.SourceAddr.String(), constraints, selected.String(), []getproviders.Hash{hash})
	return diags
}

func quoteHashes(hashes []getproviders.Hash) string {
	parts := make([]string, len(hashes))
	for n, h := range hashes {
		parts[n] = fmt.Sprintf("%q", string(h))
	}
	return strings.Join(parts, ", ")
}

// prune removes lock entries for registry module calls that are no longer in
// the configuration, or refuses to if the lock file is read-only. It does
// nothing if installation failed, because then the set of calls seen may be
// incomplete.
func (l *moduleLocker) prune(installDiags tfdiags.Diagnostics) tfdiags.Diagnostics {
	var diags tfdiags.Diagnostics
	if l == nil || installDiags.HasErrors() {
		return diags
	}
	for key := range l.locks.AllModules() {
		if _, seen := l.seen[key]; seen {
			continue
		}
		if l.readOnly {
			diags = diags.Append(tfdiags.Sourceless(
				tfdiags.Error,
				"Module dependency lock file is read-only",
				fmt.Sprintf("The lock file has an entry for module %q, which is no longer in the configuration, but the lock file is read-only. Run \"tofu init\" without the \"-lockfile=readonly\" flag to remove it.", key),
			))
			continue
		}
		l.locks.RemoveModule(key)
	}
	return diags
}
