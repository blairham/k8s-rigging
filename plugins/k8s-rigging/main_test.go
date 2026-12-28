// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/blairham/plugin-registry/launch"
	"github.com/blairham/stack-spec/conformance"
	"github.com/blairham/stack-spec/engine"
	"github.com/blairham/stack-spec/plugin"
	"github.com/blairham/stack-spec/plugin/dial"
	"github.com/blairham/stack-spec/plugin/serve"

	rigging "github.com/blairham/k8s-rigging"
	"github.com/blairham/k8s-rigging/cluster"
	"github.com/blairham/k8s-rigging/internal/kubetest"
)

var server *kubetest.Server

// TestMain is the plugin when a test launches this binary as one, and
// otherwise starts the envtest server when its binaries are there.
func TestMain(m *testing.M) {
	if serve.Launched() {
		main()
		return
	}
	os.Exit(kubetest.Main(m, os.Getenv("KUBEBUILDER_ASSETS"), os.Getenv("RIGGING_REQUIRE_ENVTEST") != "", os.Stderr,
		func(s *kubetest.Server) { server = s }))
}

func dialed(t *testing.T) engine.Driver {
	t.Helper()
	m := launch.New(launch.Options{Host: "plugin-test", Stderr: io.Discard})
	t.Cleanup(m.Close)
	d, err := dial.Engine(t.Context(), m, launch.Spec{Path: os.Args[0], Name: "stack/engine/k8s-rigging"})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	return d
}

func open(t *testing.T, d engine.Driver, yaml string) (engine.Engine, error) {
	t.Helper()
	opts, ok := d.Options().(*plugin.RawOptions)
	if !ok {
		t.Fatalf("options are %T", d.Options())
	}
	if yaml != "" {
		if err := opts.Set([]byte(yaml)); err != nil {
			return nil, err
		}
	}
	return d.Open(opts)
}

// TestThePluginServesItsEngine launches this test binary as the plugin and
// dials it, as a host would: its name, its options checked against the
// schema it reports, and an identity the engine refuses.
func TestThePluginServesItsEngine(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("KUBECONFIG", t.TempDir()+"/none")
	d := dialed(t)
	if d.Name() != rigging.EngineName {
		t.Errorf("Name() = %q, want %q", d.Name(), rigging.EngineName)
	}
	if _, err := open(t, d, "colour: red"); err == nil || !strings.Contains(err.Error(), "colour") {
		t.Errorf("an unknown option: %v", err)
	}
	e, err := open(t, d, "identity: {name: devtool, domain: devtool.example.dev}\npoll: 50ms\nadopt: true")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if !e.Capabilities().Accepts(engine.SessionKubernetes) {
		t.Errorf("capabilities %+v", e.Capabilities())
	}
	if _, err := open(t, d, "identity: {name: Not_A_Name, domain: x}"); err == nil {
		t.Error("an invalid identity was accepted")
	}
}

// TestOpenPassesTheOptions: the options reach rigging's engine, and
// secrets come from the process.
func TestOpenPassesTheOptions(t *testing.T) {
	lookup := func(k string) (string, bool) { return "v-" + k, true }
	d := driver{env: lookup, environ: func() []string { return nil }, scratch: t.TempDir}
	e, err := d.Open(&Options{Poll: time.Second})
	if err != nil || e == nil {
		t.Fatalf("open: %v", err)
	}
	// The plugin builds images, from the host's directory by default.
	if !e.Capabilities().Has(engine.FeatureBuild) {
		t.Errorf("build not claimed: %v", e.Capabilities().Features)
	}
	if _, err := d.Open(nil); err != nil {
		t.Errorf("no options: %v", err)
	}
	if _, err := d.Open(&Options{Registry: RegistryOptions{Push: "localhost:5001"}, ProjectDir: t.TempDir()}); err != nil {
		t.Errorf("a registry: %v", err)
	}
	if _, err := d.Open(&Options{Registry: RegistryOptions{Pull: "x:1"}}); err == nil {
		t.Error("a registry with no push host was accepted")
	}
}

// TestConformanceOverTheWire runs stack-spec's engine suite on the envtest
// tier through this binary served as a plugin: the engine a host downloads,
// dialed as the host dials it, with the session crossing as a kubeconfig.
func TestConformanceOverTheWire(t *testing.T) {
	if server == nil {
		t.Skip("KUBEBUILDER_ASSETS is not set: no envtest binaries")
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("KUBECONFIG", t.TempDir()+"/none")
	kc, err := server.Kubeconfig("envtest")
	if err != nil {
		t.Fatal(err)
	}
	sess := cluster.FromProvider(kubetest.Session(t, kc))
	c, err := cluster.Connect(t.Context(), sess)
	if err != nil {
		t.Fatal(err)
	}
	kubetest.Controller(t, c.Dynamic, "", kubetest.ControllerOptions{FinalizeNamespaces: true})
	d := dialed(t)
	opts, _ := d.Options().(*plugin.RawOptions) //nolint:errcheck // checked in TestThePluginServesItsEngine
	if err := opts.Set([]byte("poll: 20ms")); err != nil {
		t.Fatal(err)
	}
	conformance.Engine(t, conformance.EngineHarness{
		Driver:  d,
		Options: opts,
		Session: func(context.Context) (engine.Session, error) { return sess, nil },
		Service: conformance.Service{Image: "example.dev/echo:1", Port: 8080},
		Timeout: 30 * time.Second,
		Poll:    20 * time.Millisecond,
	})
}
