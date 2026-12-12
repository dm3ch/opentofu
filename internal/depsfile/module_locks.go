// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package depsfile

import (
	"fmt"
	"sort"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/gohcl"
	"github.com/hashicorp/hcl/v2/hclwrite"
	"github.com/zclconf/go-cty/cty"

	"github.com/opentofu/opentofu/internal/getproviders"
	"github.com/opentofu/opentofu/internal/tfdiags"
)

// ModuleLock is the lock information for one remote module call, identified
// by its static module key (for example "network.flow_logs"), as used in
// .terraform/modules/modules.json.
//
// This is a proof-of-concept: only registry modules are supported, and the
// design is described in rfc/20261212-module-dependency-locking.md.
type ModuleLock struct {
	// Key is the static module call path, such as "network.flow_logs".
	Key string
	// Source is the normalized module source address as written in the
	// calling module.
	Source string
	// Constraints is the call's version argument, informational only.
	Constraints string
	// Version is the exact registry version that was selected.
	Version string
	// Hashes are checksums of the installed package.
	Hashes []getproviders.Hash
}

// Module returns the lock for the module call with the given key, or nil.
func (l *Locks) Module(key string) *ModuleLock {
	if l.modules == nil {
		return nil
	}
	return l.modules[key]
}

// AllModules returns a copy of the map of module locks, keyed by module key.
func (l *Locks) AllModules() map[string]*ModuleLock {
	ret := make(map[string]*ModuleLock, len(l.modules))
	for k, v := range l.modules {
		ret[k] = v
	}
	return ret
}

// SetModule stores a lock for a module call, replacing any previous one.
func (l *Locks) SetModule(lock ModuleLock) {
	if l.modules == nil {
		l.modules = make(map[string]*ModuleLock)
	}
	hashes := append([]getproviders.Hash(nil), lock.Hashes...)
	sort.Slice(hashes, func(i, j int) bool { return hashes[i] < hashes[j] })
	lock.Hashes = hashes
	l.modules[lock.Key] = &lock
}

// RemoveModule removes the lock for the given module call, if any.
func (l *Locks) RemoveModule(key string) {
	delete(l.modules, key)
}

// ModuleLocksEqual reports whether the two Locks have the same module
// selections. As for providers, constraints are informational and are not
// compared.
func (l *Locks) ModuleLocksEqual(other *Locks) bool {
	if len(l.modules) != len(other.modules) {
		return false
	}
	for key, a := range l.modules {
		b, ok := other.modules[key]
		if !ok || a.Source != b.Source || a.Version != b.Version || len(a.Hashes) != len(b.Hashes) {
			return false
		}
		for i := range a.Hashes {
			if a.Hashes[i] != b.Hashes[i] {
				return false
			}
		}
	}
	return true
}

func (l *Locks) copyModulesInto(dst *Locks) {
	for _, m := range l.modules {
		dst.SetModule(*m)
	}
}

// moduleLockFileSchema is the body schema of a "module" block.
type moduleLockBody struct {
	Source      string   `hcl:"source"`
	Constraints *string  `hcl:"constraints"`
	Version     string   `hcl:"version"`
	Hashes      []string `hcl:"hashes,optional"`
}

func decodeModuleLockFromHCL(block *hcl.Block) (*ModuleLock, tfdiags.Diagnostics) {
	var diags tfdiags.Diagnostics
	var body moduleLockBody
	if hclDiags := gohcl.DecodeBody(block.Body, nil, &body); hclDiags.HasErrors() {
		diags = diags.Append(hclDiags)
		return nil, diags
	}
	ret := &ModuleLock{Key: block.Labels[0], Source: body.Source, Version: body.Version}
	if body.Constraints != nil {
		ret.Constraints = *body.Constraints
	}
	for _, s := range body.Hashes {
		h, err := getproviders.ParseHash(s)
		if err != nil {
			diags = diags.Append(&hcl.Diagnostic{
				Severity: hcl.DiagError,
				Summary:  "Invalid module hash",
				Detail:   fmt.Sprintf("Module %q lock has an invalid hash %q: %s.", ret.Key, s, err),
				Subject:  block.DefRange.Ptr(),
			})
			continue
		}
		ret.Hashes = append(ret.Hashes, h)
	}
	return ret, diags
}

func encodeModuleLocks(root *hclwrite.Body, locks *Locks) {
	keys := make([]string, 0, len(locks.modules))
	for k := range locks.modules {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		m := locks.modules[k]
		root.AppendNewline()
		b := root.AppendNewBlock("module", []string{m.Key}).Body()
		b.SetAttributeValue("source", cty.StringVal(m.Source))
		if m.Constraints != "" {
			b.SetAttributeValue("constraints", cty.StringVal(m.Constraints))
		}
		b.SetAttributeValue("version", cty.StringVal(m.Version))
		if len(m.Hashes) != 0 {
			b.SetAttributeRaw("hashes", encodeHashSetTokens(m.Hashes))
		}
	}
}
