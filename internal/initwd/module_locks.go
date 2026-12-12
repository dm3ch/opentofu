// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package initwd

import (
	"fmt"
	"strings"

	version "github.com/hashicorp/go-version"
	"github.com/hashicorp/hcl/v2"

	"github.com/opentofu/opentofu/internal/configs"
	"github.com/opentofu/opentofu/internal/depsfile"
	"github.com/opentofu/opentofu/internal/getproviders"
	"github.com/opentofu/opentofu/internal/modsdir"
	"github.com/opentofu/opentofu/internal/tfdiags"
)

// SetLocks enables module dependency locking (proof of concept, see
// rfc/20261212-module-dependency-locking.md). The given locks are consulted
// and, unless readOnly is set, updated in place during InstallModules; the
// caller is responsible for saving them.
func (i *ModuleInstaller) SetLocks(locks *depsfile.Locks, readOnly bool) {
	i.locks = locks
	i.locksReadOnly = readOnly
}

// lockInconsistency explains why an already-installed registry module can't
// be trusted as it is, or returns "" if the lock entry, the configuration
// and the manifest all agree.
func (i *ModuleInstaller) lockInconsistency(key string, req *configs.ModuleRequest, record modsdir.Record) string {
	le := i.locks.Module(key)
	if le == nil {
		return "no lock entry"
	}
	if le.Source != req.SourceAddr.String() {
		return "source address differs from lock entry"
	}
	v, err := version.NewVersion(le.Version)
	if err != nil {
		return "lock entry has an invalid version"
	}
	if !req.VersionConstraint.Check(v) {
		return "locked version does not satisfy the version constraint"
	}
	if record.Version == nil || record.Version.String() != v.String() {
		return "installed version differs from lock entry"
	}
	return ""
}

// usableLockedVersion returns the version selected by a valid lock entry for
// this call, or nil if the registry should make a fresh selection.
func (i *ModuleInstaller) usableLockedVersion(key string, req *configs.ModuleRequest) *version.Version {
	if i.locks == nil || i.upgrading {
		return nil
	}
	le := i.locks.Module(key)
	if le == nil || le.Source != req.SourceAddr.String() {
		return nil
	}
	v, err := version.NewVersion(le.Version)
	if err != nil || !req.VersionConstraint.Check(v) {
		return nil
	}
	return v
}

// lockInstalledPackage hashes the freshly installed package in instPath and
// either verifies it against the lock entry (usedLock) or records it.
// hashPackage returns the package hash; see getmodules.PackageFetcher.FetchedPackageHash.
func (i *ModuleInstaller) lockInstalledPackage(key string, req *configs.ModuleRequest, v *version.Version, usedLock bool, hashPackage func() (string, error)) hcl.Diagnostics {
	if i.locks == nil {
		return nil
	}
	var diags hcl.Diagnostics

	sum, err := hashPackage()
	if err != nil {
		return diags.Append(&hcl.Diagnostic{
			Severity: hcl.DiagError,
			Summary:  "Failed to checksum module package",
			Detail:   fmt.Sprintf("Could not compute a checksum for module %q: %s.", req.Name, err),
			Subject:  req.CallRange.Ptr(),
		})
	}
	hash := getproviders.Hash(sum)
	entry := i.locks.Module(key)
	constraints := req.VersionConstraint.String()

	contains := func(hs []getproviders.Hash) bool {
		for _, h := range hs {
			if h == hash {
				return true
			}
		}
		return false
	}

	if usedLock {
		if !contains(entry.Hashes) {
			return diags.Append(&hcl.Diagnostic{
				Severity: hcl.DiagError,
				Summary:  "Module package does not match the dependency lock file",
				Detail: fmt.Sprintf(
					"The package selected for module %q (version %s) has the checksum %q, but the dependency lock file records only %s.\n\nThis can happen if the package was modified upstream after it was locked, for example because a Git tag was moved, or if a registry served different content than before. If you trust the new content, run \"tofu init -upgrade\" to record it.",
					key, v, hash, hashList(entry.Hashes),
				),
				Subject: req.CallRange.Ptr(),
			})
		}
		if entry.Constraints != constraints && !i.locksReadOnly {
			updated := *entry
			updated.Constraints = constraints
			i.locks.SetModule(updated)
		}
		return diags
	}

	if i.locksReadOnly {
		if entry != nil && entry.Version == v.String() && contains(entry.Hashes) {
			return diags
		}
		return diags.Append(&hcl.Diagnostic{
			Severity: hcl.DiagError,
			Summary:  "Module dependency lock file is read-only",
			Detail:   fmt.Sprintf("Module %q would be recorded as version %s with checksum %q, but the lock file is read-only. To record this selection, run \"tofu init\" without the \"-lockfile=readonly\" flag.", key, v, hash),
			Subject:  req.CallRange.Ptr(),
		})
	}

	i.locks.SetModule(depsfile.ModuleLock{
		Key:         key,
		Source:      req.SourceAddr.String(),
		Constraints: constraints,
		Version:     v.String(),
		Hashes:      []getproviders.Hash{hash},
	})
	return diags
}

func hashList(hs []getproviders.Hash) string {
	parts := make([]string, len(hs))
	for n, h := range hs {
		parts[n] = fmt.Sprintf("%q", string(h))
	}
	return strings.Join(parts, ", ")
}

// pruneModuleLocks removes lock entries for registry module calls that no
// longer exist in the configuration. It does nothing if installation failed,
// because then the set of calls seen may be incomplete.
func (i *ModuleInstaller) pruneModuleLocks(installDiags tfdiags.Diagnostics) tfdiags.Diagnostics {
	var diags tfdiags.Diagnostics
	if i.locks == nil || installDiags.HasErrors() {
		return diags
	}
	for key := range i.locks.AllModules() {
		if _, seen := i.lockSeen[key]; seen {
			continue
		}
		if i.locksReadOnly {
			diags = diags.Append(tfdiags.Sourceless(
				tfdiags.Error,
				"Module dependency lock file is read-only",
				fmt.Sprintf("The lock file has an entry for module %q, which is no longer in the configuration, but the lock file is read-only. Run \"tofu init\" without the \"-lockfile=readonly\" flag to remove it.", key),
			))
			continue
		}
		i.locks.RemoveModule(key)
	}
	return diags
}
