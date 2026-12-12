# Module Dependency Locking

Issue: https://github.com/opentofu/opentofu/issues/586

OpenTofu records the exact provider packages it selected, with checksums, in the [dependency lock file](https://opentofu.org/docs/language/files/dependency-lock/) and rejects a package that does not match. It does nothing equivalent for modules, so two `tofu init` runs on the same configuration can install different module content without any warning:

- A registry `version = "~> 1.2"` resolves to the newest match whenever `.terraform/modules` is empty. `.terraform/modules/modules.json` remembers the last selection but is not meant to be committed.
- No checksum is recorded, so a re-tagged or tampered package installs silently.
- Constraints inside called modules make transitive dependencies drift even when the root configuration does not change.

Modules are code that OpenTofu evaluates, and that can execute programs through provisioners or the `external` data source. They deserve the same protection as providers.

Background:

- [#586](https://github.com/opentofu/opentofu/issues/586) is the request, open since 2023, with a first sketch from the core team in [April 2024](https://github.com/opentofu/opentofu/issues/586#issuecomment-2085615772). Terraform has the same request: [hashicorp/terraform#31301](https://github.com/hashicorp/terraform/issues/31301).
- Only registry sources have versions. Other sources go through go-getter, which can only install "whatever is current", so locking them needs more design ([#2495](https://github.com/opentofu/opentofu/issues/2495)).
- Implemented: [opentofu/registry#4113](https://github.com/opentofu/registry/pull/4113) makes the public registry serve downloads pinned to the commit first discovered for a tag, and record when each version was discovered. That closed [#1942](https://github.com/opentofu/opentofu/issues/1942) and [#1545](https://github.com/opentofu/opentofu/issues/1545). The module registry protocol still serves **no content checksums** (unlike providers), so the lock hash is computed locally on first use.
- Overlapping open proposals:
  - [#3540](https://github.com/opentofu/opentofu/pull/3540) "Module Version Locking" is also registry-only. It keys entries by source, records `h1:` and `zh:` hashes, and only locks modules that declare themselves read-only through the metadata file proposed in [#3252](https://github.com/opentofu/opentofu/pull/3252) (on hold). This RFC verifies at install time instead, which needs no such declaration, and keys entries per module call.
  - [#4071](https://github.com/opentofu/opentofu/pull/4071) (remote dependency caching, draft) also proposes module lock entries, plus a global cache. This RFC is narrower and needs no cache.
  - A lock entry is also what a module cache is missing. Without one, OpenTofu cannot tell which package a call needs, or what it should contain, until it has fetched it, so every `init` on a clean checkout downloads everything again ([#1199](https://github.com/opentofu/opentofu/issues/1199), [#1086](https://github.com/opentofu/opentofu/issues/1086)). This RFC adds no cache, but records what one would need (see [Future Considerations](#future-considerations)).
  - [#3990](https://github.com/opentofu/opentofu/issues/3990) (minimum module age) and [#1969](https://github.com/opentofu/opentofu/issues/1969) (moved tags) concern version selection and complement a lock.

## Proposed Solution

Record module package selections and checksums in the dependency lock file, and verify them in `tofu init`. **The initial scope is modules installed from a module registry.** Other source types are not locked yet, and the design lets them be added without changing existing entries (see [Future Considerations](#future-considerations)).

Out of scope: a global module cache (#4071, #1199), version constraints for non-registry sources (#2495), declaring modules read-only (#3252), re-verifying content on every command, and lock files shared between configurations.

### User Documentation

`tofu init` and `tofu get` treat registry module calls like providers: with a lock entry they install exactly the recorded version and fail on a checksum mismatch; without one they select, install and record (trust on first use); `tofu init -upgrade` re-selects.

Each registry module call gets one entry in `.terraform.lock.hcl`:

```hcl
module "network" {
  source      = "registry.opentofu.org/terraform-aws-modules/vpc/aws"
  constraints = "~> 5.0"
  version     = "5.8.1"
  hashes      = ["h1:3pi8UzZsZ0LH4fl7cglkLKkSXPPol8cugI1iqwNw+VA="]
}

module "network.flow_logs" { # nested call: root -> network -> flow_logs
  source  = "registry.opentofu.org/example/flow-logs/aws"
  version = "2.0.3"
  hashes  = ["h1:Qb0yD3x8l7JkPz0b2yNf4mXHcQ6W5v1c3d0Zx1rQ4oM="]
}
```

- **Label**: the module key (`network.flow_logs`), the same static key `modules.json` uses, without `count`/`for_each` instance keys. The lock file decoder already reserves `module "path"` blocks. Keying by call lets one source be called twice with different constraints and covers transitive modules: a locked parent has fixed content, so its child calls are fixed too.
- `source`: the address as written, after existing normalization.
- `constraints`: the call's `version` argument, if any. Informational, as for providers: it shows in a diff why an entry changed.
- `version`: the exact version selected.
- `hashes`: `h1:` checksums of the installed package.

| Situation | `tofu init` | `-upgrade` | `-lockfile=readonly` |
|---|---|---|---|
| No entry | Select, install, record | Same | Error |
| Entry matches `source`/`constraints` | Install the recorded version, verify hash | Re-select, replace entry | As `init` |
| `source` changed or `version` violates `constraints` | Re-select, rewrite entry | Same | Error |
| Hash mismatch | Error; fetched directory removed | Re-select, record new hash | Error |
| Entry for a removed call | Entry removed | Same | Error |

On a mismatch the error names the module call and both hashes, and says to run `tofu init -upgrade` if the new content is trusted. If a locked version is no longer served by the registry, the error says the same.

Commands that use the installed modules, such as `tofu plan` and `tofu apply`, report an entry that contradicts the configuration or the installed module (a different source, a locked version that no longer satisfies the constraint, or a different installed version, as after pulling a change to the lock file without running `tofu init`). They report it as an "Inconsistent dependency lock file" error, as for providers. A call with no entry is not an error there, so that configurations which have not been through a locking `tofu init` keep working; only `init` adds entries.

Module calls from other sources (Git, OCI, archives, local paths) behave exactly as today and get no entry; `tofu init -from-module` is unaffected. The documentation says plainly that only registry modules are locked. To get a similar guarantee for other sources today, pin the address to a commit or OCI digest.

When adopting this on an existing project, `init` does not trust whatever is already in `.terraform/modules` (its origin is unknown, and a module may have written into its directory), so it installs each registry module again once to record it. That needs registry access once; environments that rely on a pre-populated `.terraform/modules` and have no registry access must commit lock entries first.

### Technical Approach

**Selection.** With a usable entry, the installer asks the registry only for the location of the recorded `version` and fetches it. Otherwise, or with `-upgrade`, it runs the existing selection (version list, newest satisfying version, location). No change to go-getter or to the registry protocol.

**Hash.** `h1:` as for provider packages, using the same code (`getproviders.DirHashV1`, which `PackageHashV1` now also calls). Three module-specific decisions:

- It covers the **whole package**, not the `//subdir`, because modules can reference sibling directories with `../`. Calls into different subdirs of one package get separate entries with the same hash.
- It is computed from the package **as originally fetched**. When several calls use one package, the fetcher downloads it once and copies it with `copy.CopyDir`, which skips every dot file and directory. Hashing each call's own directory would give the first call and the copies different hashes, and removing the first call later would turn a copy into the first fetch and break verification.
- Top-level **`.git` and `.hg` are excluded**. Registries may delegate to a Git repository (the public one does), and the `.git` content (pack file names, shallow state) is not a function of the commit, so it would differ between machines.

The hash is computed right after the package is fetched and before the configuration is loaded, so modules that write into their own directory (such as `archive_file` under `path.module`) cannot cause false mismatches, and no module has to declare itself read-only to be lockable.

**Verification outside `init`.** `Config.VerifyDependencySelections`, which plan and apply already call for providers, also checks each registry module that has a lock entry. Nothing is re-hashed there.

**Code changes** (under `internal/`):

- `depsfile`: a `ModuleLock` type and `module` blocks in the file format, replacing today's "not yet supported" warning, sharing the hash parsing and normalization with provider locks. `Locks.Equal`, `DeepCopy` and the lock file writer include modules; `Empty` keeps its provider-only meaning.
- `getproviders`: `DirHashV1`, the directory hash with an optional file filter.
- `getmodules`: `PackageFetcher.FirstInstallDir`, which tells the installer where a package was originally fetched.
- `initwd`: a `moduleLocker` that `ModuleInstaller` consults in `moduleInstallWalker` (shared by the legacy path and the new-runtime path) and in `installRegistryModule`. The version selection moves into its own method so the lock can bypass it.
- `configs`: the module checks in `VerifyDependencySelections`.
- `command`: `Meta.installModules` loads and saves the locks for `tofu init` and `tofu get`; `init` also drops entries when a configuration has no module calls left, because it skips module installation then.
- `modsdir`: unchanged. `modules.json` stays as the install-location index that static analysers read (#586); the lock file records selection and checksum.

**Compatibility.** Existing provider-only lock files work unchanged. The `module` block type is already reserved: older OpenTofu parses and ignores it with a warning. Terraform behaves the same: verified with Terraform v1.17.3 that a lock file with a `module` block initializes with a warning, but a later `terraform init` that changed providers rewrote the file without it. So module locks do not survive if both tools run `init` in one directory, which is unsupported here. This is milder than the "Terraform rejects module blocks" assumption recorded in #586 and #4071.

**Validation.** A proof of concept in the same pull request implements this. It has hermetic tests with a fake registry (registry-hosted and delegated packages), fixture-driven lock file tests, and tests against the real public registry, gated by `TF_ACC=1` like the existing network tests, including an end-to-end test of the built binary. It was also run by hand against the public registry, including transitive modules, modules used from `tofu test` `run` blocks, and clean-checkout reinstalls with `-lockfile=readonly`. Not validated: Windows, and the experimental new runtime end to end (it fails on the modules tried, with or without this change, so only the shared walker is exercised).

### Open Questions

1. **File name.** Recommendation: keep `.terraform.lock.hcl`, since `module` blocks are already reserved and tolerated; no rename and no change for Renovate/Dependabot/Terragrunt beyond a new block type. Alternative from #4071: a new `.opentofu.lock.hcl` read in preference to the old file. Another: a separate module-only file, which leaves the provider lock untouched but gives two lock files and splits `-lockfile=readonly`.
2. **Key by call or by source+version?** Recommendation: by call. It matches `modules.json`, handles identical sources with different constraints, and has simple semantics for transitive modules. Cost: duplicated hashes when many calls share a package. #3540 keys by source, which deduplicates but needs duplicate labels or a version in the label when one source resolves to two versions.
3. **Feedback for unlocked calls.** Recommendation: no diagnostics by default, since their behavior is unchanged, but document it. Alternatives: a warning listing them on every `init` (noisy for Git-heavy projects), or an opt-in setting that makes unlocked remote modules an error.
4. **Registry immutability.** The registry protocol has no checksum field, so the lock hash is the only integrity check. This RFC treats a different hash for a locked version as an error, resolved with `-upgrade`. Is that acceptable for private registries that might re-publish versions?
5. **Offline adoption.** Installing modules that have no lock entry again needs registry access once. Is that acceptable, or should `init` be able to record entries from an existing `.terraform/modules`? That directory may have been modified by a self-modifying module, which would later make the recorded hash fail on a clean install.
6. **Cross-platform hashes.** Git checkouts on Windows can convert line endings (`core.autocrlf`), which would make a lock recorded on Linux or macOS fail on a Windows runner (raised in #3540). Should `init` force line-ending-neutral checkouts, normalize line endings in the hash, or leave this to the machine's Git configuration?
7. **`-upgrade` granularity.** It now upgrades providers and modules together. Is `-upgrade=providers|modules` needed in the first release?

### Future Considerations

Neither direction below needs a change to entries written by the first release.

**Registry-supplied hashes, as for providers.** For providers the registry serves hashes and `init` checks the package against them: `zh:` hashes of the release archive (which can be signed) and, since OpenTofu v1.12, `h1:` hashes too ([20251027-provider-registry-hashes](./20251027-provider-registry-hashes.md)). For modules the first hash is trust-on-first-use, because registries serve none. A registry could optionally return `hashes` for a module version, for example in the download response. `init` would require the computed hash to match one of them before recording it, and the lock would keep the union, as for providers. Registries that serve nothing behave as in this RFC. Modules differ from providers in three ways:

- A module package is platform-independent, so one `h1:` per version is enough, without the per-platform churn that `tofu providers lock` works around.
- Most registries, including the public one, delegate to Git, so there is no archive to hash. The registry would compute the `h1:` of the extracted tree when it first discovers a version, the same moment it records the commit (opentofu/registry#4113). That only works because the hash is defined identically everywhere (see Hash above; line endings are Open Question 6). A `zh:` hash would additionally let `init` verify a registry-hosted archive before extracting it.
- Hashes served by the registry that also serves the package protect against re-tagging and transport tampering, not against a malicious registry. Signing is a separate question.

This needs a small addition to the module registry protocol and a registry-side backfill for existing versions.

**Locking modules from other source types.** Each source type adds a step that runs only during `init` and turns the address into an immutable one, recorded in an optional `package` attribute:

```hcl
module "flow_logs" {
  source  = "git::https://git.example.com/modules/flow-logs.git//aws?ref=main"
  package = "git::https://git.example.com/modules/flow-logs.git?ref=0396e1f8343aadf8b250e5a44a107af7162b1fd6"
  hashes  = ["h1:Qb0yD3x8l7JkPz0b2yNf4mXHcQ6W5v1c3d0Zx1rQ4oM="]
}
```

| Source | `package` records | Notes |
|---|---|---|
| `git::`, GitHub, Bitbucket | the address with `ref` replaced by the commit | not lockable with `depth=`, which forces `ref` to be a branch and changes `.git` |
| `hg::` | the address with `ref` replaced by the changeset | |
| `oci://` | the address with `tag` replaced by `digest=sha256:...` | an address that already has `digest` is already immutable |
| `https://` archive | the address as written | lockable only with a `checksum` |
| `s3::`, `gcs::` | the address as written | lockable only with an object `version`, generation or `checksum` |
| other archives, `file::` | none | cannot be locked |

This can come in two steps: first addresses that are already immutable (a commit `ref`, an OCI `digest`, an archive with `checksum`), where only the hash is recorded and verified; then mutable refs (`ref=main`, `tag=latest`), resolved with `git rev-parse`, `hg identify --id` or an OCI tag lookup. That pins what a ref points to now, which is not a version in the #2495 sense; choosing among versions for these sources stays with #2495. The feedback question for unlocked calls (Open Question 3) matters more once much of a configuration may be unlocked.

**A global module cache.** OpenTofu already reuses a package across the calls of one run, by copying the first download. A cache would extend that across runs and working directories, and the lock entry supplies what it needs:

- A key: `version` (and `package` for other source types) says which package a call needs without asking the registry for a version list, so a clean checkout can look the package up locally first.
- A trust anchor: `hashes` say what the package must contain, so a cache hit is checked against the entry before it is used, and a damaged or poisoned cache entry is caught the same way a bad download is.
- With registry-supplied hashes (above) the hash is known before anything is fetched, so a cache can also be addressed by content and shared between calls that reach the same package through different addresses.

A cache design still has to decide things this RFC leaves alone: whether cached packages keep `.git` (excluded from the hash, but some modules read it), how modules that write into their own directory behave when the cache is shared or read-only (#3252, #2049), and the existing difference between a first fetch and later copies that lack dot files, which a shared cache would make visible between runs. [#4071](https://github.com/opentofu/opentofu/pull/4071) proposes such a cache and its own lock entries; entries as defined here are meant to be reusable by it.

**Other follow-ups.** Opt-in verification on every command, with an answer for self-modifying modules. A `tofu modules lock` command like `tofu providers lock`. Locks shared across many root modules (#586), which needs a generalized key. A supported JSON command exposing key, source, directory and locked package, so analysers stop reading `modules.json`.

## Potential Alternatives

- **Pin by hand** (exact `version`, or `?ref=<commit>` for Git): works today, but gives no checksum, no control over transitive modules, and no tooling-friendly update path.
- **Only lock modules that declare themselves read-only** (#3540 with #3252): safe for self-modifying modules, but nothing is locked until module authors or consumers add metadata files, and it depends on an RFC that is on hold.
- **Cover all source types in the first RFC:** what #586 users ultimately want, but it needs a resolution step per source type and a decision on unlockable sources. Splitting keeps the format and hash definition reviewable first.
- **A `required_modules` language construct** (suggested in #586): a larger language change that affects Terraform compatibility of configurations and doesn't help existing `module` blocks. Not precluded by this design.
- **External checksum tools** (e.g. [terrahash](https://github.com/ned1313/terrahash)): useful stopgaps, but enforcement has to happen inside `init` to cover transitive modules before any module code runs.
- **Verify on every command now:** strongest guarantee, but costs a hash per package per command and breaks self-modifying modules. Better as an opt-in on top of this RFC.
