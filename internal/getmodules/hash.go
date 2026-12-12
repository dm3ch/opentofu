// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package getmodules

import (
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/mod/sumdb/dirhash"
)

// vcsMetadataDirs are top-level directories that are excluded from the
// package hash. Their content (pack layout, shallow state, index timestamps)
// is not a function of the selected revision, so including it would make the
// hash differ between machines for an identical commit.
var vcsMetadataDirs = map[string]struct{}{
	".git": {},
	".hg":  {},
}

// PackageHash returns the "h1:" hash of the module package installed in dir,
// using the same algorithm as provider packages (getproviders.PackageHashV1)
// except that top-level VCS metadata directories are excluded. It returns a
// plain string because package getproviders cannot be imported from here
// without an import cycle through package addrs.
func PackageHash(dir string) (string, error) {
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	all, err := dirhash.DirFiles(dir, "")
	if err != nil {
		return "", err
	}
	files := make([]string, 0, len(all))
	for _, name := range all {
		first, _, _ := strings.Cut(name, "/")
		if _, skip := vcsMetadataDirs[first]; skip {
			continue
		}
		files = append(files, name)
	}
	s, err := dirhash.Hash1(files, func(name string) (io.ReadCloser, error) {
		return os.Open(filepath.Join(dir, filepath.FromSlash(name)))
	})
	return s, err
}
