// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package image

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"

	spec "github.com/blairham/stack-spec/stack"
)

// tagPrefix starts every content tag, so one is told from a hand-made tag.
const tagPrefix = "h-"

// tagVersion is mixed into every hash: change it when what is hashed
// changes, so an old tag is never taken for a new build's.
const tagVersion = "rigging-image-v1"

// ContentTag is the tag of the image b builds from root on platform: "h-"
// and the first 20 hex digits of a SHA-256 over the build's settings and
// every file of its context, by path, mode and content. The same inputs
// always give the same tag, so an image already pushed under it is not
// built again. The context's .git directory and what its .dockerignore
// names are left out, as docker leaves them out of what it sends; a
// .dockerignore with an exception ("!") is not interpreted, and then every
// file counts, so a change is never missed.
func ContentTag(root fs.FS, b spec.Build, platform string) (string, error) {
	ctx := path.Clean(cmpOr(b.Context, "."))
	if !fs.ValidPath(ctx) {
		return "", fmt.Errorf("build context %q is outside the stack's root", b.Context)
	}
	sub, err := fs.Sub(root, ctx)
	if err != nil {
		return "", err
	}
	ignore, err := dockerignore(sub)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	// A hash never fails to take a write: each field is written whole,
	// its length first, so no two sets of fields hash alike.
	field := func(k, v string) {
		h.Write([]byte(k + "=" + strconv.Itoa(len(v)) + ":" + v + "\n"))
	}
	field("version", tagVersion)
	field("dockerfile", cmpOr(b.Dockerfile, "Dockerfile"))
	field("target", b.Target)
	field("platform", platform)
	for _, k := range slices.Sorted(maps.Keys(b.Args)) {
		field("arg", k+"="+b.Args[k])
	}
	err = fs.WalkDir(sub, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == "." {
			return nil
		}
		if d.IsDir() && p == ".git" || ignore(p) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		field("path", p)
		field("mode", info.Mode().String())
		if !info.Mode().IsRegular() {
			return nil
		}
		return hashFile(h, sub, p)
	})
	if err != nil {
		return "", fmt.Errorf("hashing build context %q: %w", ctx, err)
	}
	return tagPrefix + hex.EncodeToString(h.Sum(nil))[:20], nil
}

func hashFile(w io.Writer, fsys fs.FS, p string) (err error) {
	f, err := fsys.Open(p)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	n, err := io.Copy(w, f)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "\nsize=%d\n", n)
	return err
}

// dockerignore reads the context's .dockerignore into a matcher. Each line
// is a path.Match pattern from the context's root; a pattern that matches
// a directory leaves out all of it. A pattern with an exception gives a
// matcher that ignores nothing.
func dockerignore(fsys fs.FS) (func(string) bool, error) {
	none := func(string) bool { return false }
	data, err := fs.ReadFile(fsys, ".dockerignore")
	if errors.Is(err, fs.ErrNotExist) {
		return none, nil
	}
	if err != nil {
		return nil, err
	}
	var patterns []string
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch {
		case line == "" || strings.HasPrefix(line, "#"):
			continue
		case strings.HasPrefix(line, "!"):
			return none, nil
		}
		line = strings.TrimPrefix(path.Clean("/"+line), "/")
		if _, err := path.Match(line, ""); err != nil {
			return none, nil //nolint:nilerr // a pattern docker reads differently: count every file
		}
		patterns = append(patterns, line)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return func(p string) bool {
		return slices.ContainsFunc(patterns, func(pat string) bool {
			ok, err := path.Match(pat, p) // every pattern was checked as it was read
			return err == nil && ok
		})
	}, nil
}

func cmpOr(v, def string) string {
	if v == "" {
		return def
	}
	return v
}
