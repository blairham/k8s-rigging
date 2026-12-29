// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Command k8s-rigging is the k8s-rigging engine as a plugin, published at
// stack/engine/k8s-rigging: package rigging's engine, served with
// stack-spec's plugin/serve. A host launches it; run by hand, it says so and
// exits.
//
// The library never reads the process; this binary is where the process
// comes in. The plugin runs on the host's machine with the host's
// environment, so the values of the stack's caller-supplied secrets are read
// from this process's environment.
package main

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/blairham/stack-spec/engine"
	"github.com/blairham/stack-spec/plugin/serve"
	"github.com/google/go-containerregistry/pkg/authn"

	rigging "github.com/blairham/k8s-rigging"
	"github.com/blairham/k8s-rigging/capability"
	"github.com/blairham/k8s-rigging/identity"
	"github.com/blairham/k8s-rigging/image"
)

func main() {
	if !serve.Launched() {
		fmt.Fprintln(os.Stderr, "k8s-rigging is a stack/engine plugin: a host such as kind-compose launches it")
		os.Exit(1)
	}
	serve.Engine(driver{env: os.LookupEnv, environ: os.Environ, scratch: os.TempDir})
}

// Options are what a backend may set for the engine: the identity it acts
// as, whether it adopts objects it did not create, and how often it checks
// readiness.
type Options struct {
	// Identity is who the engine acts as. Empty means rigging's default.
	Identity IdentityOptions `yaml:"identity"`
	// Adopt lets Up take over objects of the same name it did not create.
	Adopt bool `yaml:"adopt"`
	// Poll is how often a deletion and the in-cluster registry's pod are
	// checked. Zero means a second. Readiness is watched, not polled.
	Poll time.Duration `yaml:"poll"`
	// ProjectDir is the directory the stack's build contexts are relative
	// to. Empty means the plugin's working directory, which is the host's.
	ProjectDir string `yaml:"projectDir"`
	// Docker is the docker program that builds images. Empty means
	// "docker" on the PATH.
	Docker string `yaml:"docker"`
	// Platform is the platform images are built for, such as
	// "linux/amd64". Empty means docker's default.
	Platform string `yaml:"platform"`
	// Registry is where built images are pushed and pulled from. Empty
	// means the cluster's own, published by its provider or by KEP-1755.
	Registry RegistryOptions `yaml:"registry"`
	// InClusterRegistry runs a registry in the cluster when it has none.
	InClusterRegistry bool `yaml:"inClusterRegistry"`
}

// RegistryOptions is a registry as a backend writes it.
type RegistryOptions struct {
	// Push is the host[:port] this machine pushes to.
	Push string `yaml:"push"`
	// Pull is the host[:port] nodes pull from. Empty means Push.
	Pull string `yaml:"pull"`
}

// IdentityOptions is identity.Identity as a backend writes it.
type IdentityOptions struct {
	// Name is the field manager and the prefix of namespaces and contexts.
	Name string `yaml:"name"`
	// Domain prefixes every label and annotation, and names the API group.
	Domain string `yaml:"domain"`
	// PartOf is the app.kubernetes.io/part-of value on every object.
	PartOf string `yaml:"partOf"`
}

// driver opens rigging's engine with the backend's options and the
// process's environment for secrets.
type driver struct {
	env func(string) (string, bool)
	// environ and scratch default to the process's environment and
	// temporary directory.
	environ func() []string
	scratch func() string
}

func (driver) Name() string { return rigging.EngineName }
func (driver) Options() any { return &Options{} }

func (d driver) Open(options any) (engine.Engine, error) {
	var o Options
	if p, ok := options.(*Options); ok && p != nil {
		o = *p
	}
	opts := rigging.Options{Env: d.env, Adopt: o.Adopt, Poll: o.Poll, InClusterRegistry: o.InClusterRegistry}
	if o.Identity != (IdentityOptions{}) {
		opts.Identity = identity.Identity{Name: o.Identity.Name, Domain: o.Identity.Domain, PartOf: o.Identity.PartOf}
	}
	if o.Registry != (RegistryOptions{}) {
		if o.Registry.Push == "" {
			return nil, errors.New("k8s-rigging: the registry option needs push")
		}
		opts.Registry = &capability.Registry{Push: o.Registry.Push, Pull: o.Registry.Pull}
	}
	dir, err := filepath.Abs(cmp.Or(o.ProjectDir, "."))
	if err != nil {
		return nil, err
	}
	// Builds use docker's own credentials and this process's environment
	// (DOCKER_HOST, DOCKER_CONFIG and the rest), as docker run by hand would.
	opts.ProjectDir = dir
	opts.Builder = &image.Builder{
		Keychain: authn.DefaultKeychain,
		Docker:   o.Docker,
		Platform: o.Platform,
		Scratch:  d.scratch(),
		Env:      d.environ(),
	}
	return rigging.New(opts)
}
