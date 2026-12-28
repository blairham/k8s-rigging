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
	"fmt"
	"os"
	"time"

	"github.com/blairham/stack-spec/engine"
	"github.com/blairham/stack-spec/plugin/serve"

	rigging "github.com/blairham/k8s-rigging"
	"github.com/blairham/k8s-rigging/identity"
)

func main() {
	if !serve.Launched() {
		fmt.Fprintln(os.Stderr, "k8s-rigging is a stack/engine plugin: a host such as kind-compose launches it")
		os.Exit(1)
	}
	serve.Engine(driver{env: os.LookupEnv})
}

// Options are what a backend may set for the engine: the identity it acts
// as, whether it adopts objects it did not create, and how often it checks
// readiness.
type Options struct {
	// Identity is who the engine acts as. Empty means rigging's default.
	Identity IdentityOptions `yaml:"identity"`
	// Adopt lets Up take over objects of the same name it did not create.
	Adopt bool `yaml:"adopt"`
	// Poll is how often readiness is checked. Zero means a second.
	Poll time.Duration `yaml:"poll"`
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
}

func (driver) Name() string { return rigging.EngineName }
func (driver) Options() any { return &Options{} }

func (d driver) Open(options any) (engine.Engine, error) {
	var o Options
	if p, ok := options.(*Options); ok && p != nil {
		o = *p
	}
	opts := rigging.Options{Env: d.env, Adopt: o.Adopt, Poll: o.Poll}
	if o.Identity != (IdentityOptions{}) {
		opts.Identity = identity.Identity{Name: o.Identity.Name, Domain: o.Identity.Domain, PartOf: o.Identity.PartOf}
	}
	return rigging.New(opts)
}
