// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package depsfile

import (
	"fmt"
	"sort"

	version "github.com/hashicorp/go-version"
	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/gohcl"
	"github.com/hashicorp/hcl/v2/hclwrite"
	"github.com/zclconf/go-cty/cty"

	"github.com/opentofu/opentofu/internal/getproviders"
	"github.com/opentofu/opentofu/internal/tfdiags"
)

// ModuleLock represents lock information for one module call that was
// installed from a module registry.
//
// Module locks are keyed by the call's static module path, the same key used
// in .terraform/modules/modules.json, such as "network.flow_logs". Every
// instance of a call that uses count or for_each shares one lock, because they
// all come from one module block.
type ModuleLock struct {
	// key is the dot-separated path of module call names leading to the call,
	// not including any instance keys.
	key string

	// source is the module source address as it was written in the calling
	// module, in the normalized form produced by addrs.ModuleSource.String.
	source string

	// constraints is the call's version argument, if any. As for providers,
	// it is only a hint for the UI, so that a change to the lock file shows
	// why it happened, and is not used to make installation decisions.
	constraints string

	// version is the exact version of the module that was selected.
	version string

	// hashes are checksums of the installed module package, as produced by
	// getproviders.DirHashV1 with module-specific exclusions. They are
	// logically a set and are kept sorted and de-duplicated.
	hashes []getproviders.Hash
}

// NewModuleLock constructs a ModuleLock. The given hashes are normalized into
// sorted, de-duplicated form, possibly modifying the given slice.
func NewModuleLock(key, source, constraints, version string, hashes []getproviders.Hash) *ModuleLock {
	return &ModuleLock{
		key:         key,
		source:      source,
		constraints: constraints,
		version:     version,
		hashes:      normalizeHashes(hashes),
	}
}

// Key returns the static module call path this lock applies to.
func (l *ModuleLock) Key() string { return l.key }

// Source returns the normalized module source address of the call.
func (l *ModuleLock) Source() string { return l.source }

// Constraints returns the version constraints that were in effect when the
// selection was made, or an empty string. It is informational only.
func (l *ModuleLock) Constraints() string { return l.constraints }

// Version returns the selected module version.
func (l *ModuleLock) Version() string { return l.version }

// AllHashes returns the recorded package hashes. The caller must not modify
// the result.
func (l *ModuleLock) AllHashes() []getproviders.Hash { return l.hashes }

// ContainsHash returns true if the given hash is one of the recorded hashes.
func (l *ModuleLock) ContainsHash(h getproviders.Hash) bool {
	for _, have := range l.hashes {
		if have == h {
			return true
		}
	}
	return false
}

// Module returns the stored lock for the module call with the given key, or
// nil if that call currently has no lock.
func (l *Locks) Module(key string) *ModuleLock {
	return l.modules[key]
}

// AllModules returns a copy of the map of module locks, keyed by module call
// key. The map is a copy, but the locks in it are not.
func (l *Locks) AllModules() map[string]*ModuleLock {
	ret := make(map[string]*ModuleLock, len(l.modules))
	for k, v := range l.modules {
		ret[k] = v
	}
	return ret
}

// SetModule creates a new lock for the module call with the given key,
// replacing any existing lock, and returns it. See [NewModuleLock].
func (l *Locks) SetModule(key, source, constraints, version string, hashes []getproviders.Hash) *ModuleLock {
	if l.modules == nil {
		l.modules = make(map[string]*ModuleLock)
	}
	new := NewModuleLock(key, source, constraints, version, hashes)
	l.modules[key] = new
	return new
}

// RemoveModule removes any existing lock for the module call with the given key.
func (l *Locks) RemoveModule(key string) {
	delete(l.modules, key)
}

// modulesEqual returns true if both Locks have the same module selections.
// Like [Locks.Equal] it ignores the informational version constraints.
func (l *Locks) modulesEqual(other *Locks) bool {
	if len(l.modules) != len(other.modules) {
		return false
	}
	for key, a := range l.modules {
		b, ok := other.modules[key]
		if !ok || a.source != b.source || a.version != b.version || len(a.hashes) != len(b.hashes) {
			return false
		}
		for i := range a.hashes {
			if a.hashes[i] != b.hashes[i] {
				return false
			}
		}
	}
	return true
}

// copyModulesInto adds a copy of each module lock to dst.
func (l *Locks) copyModulesInto(dst *Locks) {
	for _, m := range l.modules {
		dst.SetModule(m.key, m.source, m.constraints, m.version, append([]getproviders.Hash(nil), m.hashes...))
	}
}

func decodeModuleLockFromHCL(block *hcl.Block) (*ModuleLock, tfdiags.Diagnostics) {
	var diags tfdiags.Diagnostics
	key := block.Labels[0]

	content, hclDiags := block.Body.Content(&hcl.BodySchema{
		Attributes: []hcl.AttributeSchema{
			{Name: "source", Required: true},
			{Name: "constraints"},
			{Name: "version", Required: true},
			{Name: "hashes"},
		},
	})
	diags = diags.Append(hclDiags)

	var source, constraints, ver string
	decodeString := func(name string, into *string) {
		attr := content.Attributes[name]
		if attr == nil {
			return
		}
		diags = diags.Append(gohcl.DecodeExpression(attr.Expr, nil, into))
	}
	decodeString("source", &source)
	decodeString("constraints", &constraints)
	decodeString("version", &ver)

	if attr := content.Attributes["version"]; attr != nil && ver != "" {
		if _, err := version.NewVersion(ver); err != nil {
			diags = diags.Append(&hcl.Diagnostic{
				Severity: hcl.DiagError,
				Summary:  "Invalid module version",
				Detail:   fmt.Sprintf("The selected version for module %q is %q, which is not a valid version number: %s.", key, ver, err),
				Subject:  attr.Expr.Range().Ptr(),
			})
		}
	}

	hashes, moreDiags := decodeHashesArgument("module", content.Attributes["hashes"])
	diags = diags.Append(moreDiags)

	if diags.HasErrors() {
		return nil, diags
	}
	return NewModuleLock(key, source, constraints, ver, hashes), diags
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
		body := root.AppendNewBlock("module", []string{m.key}).Body()
		body.SetAttributeValue("source", cty.StringVal(m.source))
		if m.constraints != "" {
			body.SetAttributeValue("constraints", cty.StringVal(m.constraints))
		}
		body.SetAttributeValue("version", cty.StringVal(m.version))
		if len(m.hashes) != 0 {
			body.SetAttributeRaw("hashes", encodeHashSetTokens(m.hashes))
		}
	}
}
