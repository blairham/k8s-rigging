// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package image_test

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/blairham/stack-spec/engine"
	spec "github.com/blairham/stack-spec/stack"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"

	"github.com/blairham/k8s-rigging/capability"
	"github.com/blairham/k8s-rigging/image"
)

func TestContentTag(t *testing.T) {
	fsys := fstest.MapFS{
		"app/Dockerfile":    {Data: []byte("FROM scratch\n")},
		"app/main.go":       {Data: []byte("package main\n")},
		"app/.git/HEAD":     {Data: []byte("ref: main\n")},
		"app/.dockerignore": {Data: []byte("# comment\nnotes/\n*.log\n")},
		"app/notes/a.txt":   {Data: []byte("a")},
		"app/debug.log":     {Data: []byte("x")},
		"other/file":        {Data: []byte("y")},
	}
	b := spec.Build{Context: "app"}
	base := tag(t, fsys, b, "")
	if !strings.HasPrefix(base, "h-") || len(base) != 22 {
		t.Fatalf("tag = %q", base)
	}
	if again := tag(t, fsys, b, ""); again != base {
		t.Errorf("the same inputs gave %q and %q", base, again)
	}
	changed := func(what string, f func(fstest.MapFS, *spec.Build) string) {
		t.Helper()
		m := fstest.MapFS{}
		for k, v := range fsys {
			c := *v
			m[k] = &c
		}
		bb := b
		platform := f(m, &bb)
		got := tag(t, m, bb, platform)
		if got == base {
			t.Errorf("%s did not change the tag", what)
		}
	}
	unchanged := func(what string, f func(fstest.MapFS)) {
		t.Helper()
		m := fstest.MapFS{}
		for k, v := range fsys {
			c := *v
			m[k] = &c
		}
		f(m)
		if got := tag(t, m, b, ""); got != base {
			t.Errorf("%s changed the tag", what)
		}
	}
	changed("a file's content", func(m fstest.MapFS, _ *spec.Build) string {
		m["app/main.go"].Data = []byte("package main // x\n")
		return ""
	})
	changed("a new file", func(m fstest.MapFS, _ *spec.Build) string {
		m["app/extra"] = &fstest.MapFile{}
		return ""
	})
	changed("a file's mode", func(m fstest.MapFS, _ *spec.Build) string {
		m["app/main.go"].Mode = 0o755
		return ""
	})
	changed("a build argument", func(_ fstest.MapFS, b *spec.Build) string {
		b.Args = map[string]string{"V": "1"}
		return ""
	})
	changed("the target", func(_ fstest.MapFS, b *spec.Build) string { b.Target = "dev"; return "" })
	changed("the Dockerfile", func(_ fstest.MapFS, b *spec.Build) string { b.Dockerfile = "Other"; return "" })
	changed("the platform", func(fstest.MapFS, *spec.Build) string { return "linux/arm64" })
	unchanged("the .git directory", func(m fstest.MapFS) { m["app/.git/HEAD"].Data = []byte("ref: other\n") })
	unchanged("an ignored directory", func(m fstest.MapFS) { m["app/notes/b.txt"] = &fstest.MapFile{} })
	unchanged("an ignored file", func(m fstest.MapFS) { m["app/debug.log"].Data = []byte("more") })
	unchanged("a file outside the context", func(m fstest.MapFS) { m["other/file"].Data = []byte("z") })

	// An exception is not interpreted: every file counts.
	withBang := fstest.MapFS{}
	for k, v := range fsys {
		c := *v
		withBang[k] = &c
	}
	withBang["app/.dockerignore"].Data = []byte("*.log\n!keep.log\n")
	before := tag(t, withBang, b, "")
	withBang["app/debug.log"].Data = []byte("changed")
	if tag(t, withBang, b, "") == before {
		t.Error("with an exception in .dockerignore, an ignored file's change was missed")
	}

	if _, err := image.ContentTag(fsys, spec.Build{Context: "../up"}, ""); err == nil {
		t.Error("a context outside the root was accepted")
	}
}

func tag(t *testing.T, fsys fstest.MapFS, b spec.Build, platform string) string {
	t.Helper()
	got, err := image.ContentTag(fsys, b, platform)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// fakeDocker writes a random image where buildx was told to put one.
type fakeDocker struct {
	fail error
	runs [][]string
	mu   sync.Mutex
}

func (f *fakeDocker) Run(_ context.Context, c image.Cmd) ([]byte, error) {
	f.mu.Lock()
	f.runs = append(f.runs, c.Args)
	f.mu.Unlock()
	if f.fail != nil {
		return []byte("step 3/4 failed\n"), f.fail
	}
	i := slices.Index(c.Args, "--output")
	dest := strings.TrimPrefix(c.Args[i+1], "type=docker,dest=")
	img, err := random.Image(64, 1)
	if err != nil {
		return nil, err
	}
	tg, err := name.NewTag(c.Args[slices.Index(c.Args, "--tag")+1])
	if err != nil {
		return nil, err
	}
	return nil, tarball.WriteToFile(dest, tg, img)
}

// startRegistry starts an in-memory registry for the test, and returns its
// host:port.
func startRegistry(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://")
}

func TestEnsure(t *testing.T) {
	host := startRegistry(t)

	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "api"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "api", "Dockerfile"), []byte("FROM scratch\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := &spec.Stack{Name: "Shop", Services: map[string]spec.Service{
		"api": {Build: &spec.Build{Context: "api", Target: "run", Args: map[string]string{"B": "2", "A": "1"}}},
		"web": {Image: "example.dev/web:1"},
	}}
	docker := &fakeDocker{}
	b := &image.Builder{Runner: docker, Scratch: t.TempDir(), Platform: "linux/amd64"}
	reg := capability.Registry{Push: host, Pull: "registry.cluster:5000"}
	var events []string
	got, err := b.Ensure(t.Context(), root, s, reg, func(e engine.Event) {
		if e.Phase != engine.PhaseBuild || e.Service != "api" {
			t.Errorf("event %+v", e)
		}
		events = append(events, e.Message)
	})
	if err != nil {
		t.Fatal(err)
	}
	tg, err := image.ContentTag(os.DirFS(root), *s.Services["api"].Build, "linux/amd64")
	if err != nil {
		t.Fatal(err)
	}
	if want := "registry.cluster:5000/shop/api:" + tg; len(got) != 1 || got["api"] != want {
		t.Errorf("Ensure = %v, want api: %s", got, want)
	}
	if len(docker.runs) != 1 {
		t.Fatalf("docker ran %d times", len(docker.runs))
	}
	args := strings.Join(docker.runs[0], " ")
	for _, want := range []string{
		"buildx build", "--target run", "--platform linux/amd64",
		"--build-arg A=1 --build-arg B=2", "--tag " + host + "/shop/api:" + tg,
	} {
		if !strings.Contains(args, want) {
			t.Errorf("docker %s: missing %q", args, want)
		}
	}
	ref, err := name.ParseReference(host + "/shop/api:" + tg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = remote.Head(ref); err != nil {
		t.Errorf("the image was not pushed: %v", err)
	}

	// Already pushed: not built again.
	if _, err = b.Ensure(
		t.Context(),
		root,
		s,
		reg,
		func(e engine.Event) { events = append(events, e.Message) },
	); err != nil {
		t.Fatal(err)
	}
	if len(docker.runs) != 1 {
		t.Errorf("an image already pushed was built again")
	}
	if last := events[len(events)-1]; !strings.Contains(last, "already pushed") {
		t.Errorf("events = %q", events)
	}
	entries, err := os.ReadDir(b.Scratch)
	if err != nil || len(entries) != 0 {
		t.Errorf("scratch left behind: %v %v", entries, err)
	}
}

func TestEnsureFailures(t *testing.T) {
	reg := capability.Registry{Push: startRegistry(t)}
	root := t.TempDir()
	s := &spec.Stack{Name: "shop", Services: map[string]spec.Service{"api": {Build: &spec.Build{}}}}

	boom := errors.New("exit status 1")
	b := &image.Builder{Runner: &fakeDocker{fail: boom}, Scratch: t.TempDir()}
	_, err := b.Ensure(t.Context(), root, s, reg, nil)
	var be *image.BuildError
	if !errors.As(err, &be) || be.Service != "api" || !errors.Is(err, boom) || !strings.Contains(err.Error(), "step 3/4") {
		t.Errorf("build failure: %v", err)
	}

	b = &image.Builder{Runner: &fakeDocker{}}
	if _, err := b.Ensure(t.Context(), root, s, reg, nil); !errors.Is(err, image.ErrNoScratch) {
		t.Errorf("no scratch: %v", err)
	}
	if _, err := b.Ensure(t.Context(), root, s, capability.Registry{}, nil); err == nil {
		t.Error("a registry with no push host was accepted")
	}
}
