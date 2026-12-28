// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/blairham/k8s-rigging/cluster"
	"github.com/blairham/k8s-rigging/internal/kubetest"
)

var server *kubetest.Server

func TestMain(m *testing.M) {
	flag := os.Getenv("RIGGING_REQUIRE_ENVTEST") != ""
	os.Exit(kubetest.Main(m, os.Getenv("KUBEBUILDER_ASSETS"), flag, os.Stderr, func(s *kubetest.Server) { server = s }))
}

const shopStack = `name: shop
services:
  migrate:
    image: example.dev/migrate:1
    kubernetes: {kind: Job}
  web:
    image: example.dev/web:1
    ports: [{container: 3000, name: http}]
    dependsOn: {migrate: {condition: completed}}
`

// TestLifecycle runs the example as written against the envtest server: a
// stack up, read back and torn down through the library alone.
func TestLifecycle(t *testing.T) {
	if server == nil {
		t.Skip("KUBEBUILDER_ASSETS is not set: no envtest binaries")
	}
	t.Setenv("HOME", t.TempDir())
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "stack.yaml"), []byte(shopStack), 0o600); err != nil {
		t.Fatal(err)
	}
	kc, err := server.Kubeconfig("envtest")
	if err != nil {
		t.Fatal(err)
	}
	kcPath := filepath.Join(t.TempDir(), "config")
	if err = os.WriteFile(kcPath, kc, 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := cluster.Connect(t.Context(), cluster.FromProvider(kubetest.Session(t, kc)))
	if err != nil {
		t.Fatal(err)
	}
	kubetest.Controller(t, c.Dynamic, "", kubetest.ControllerOptions{FinalizeNamespaces: true})

	var out bytes.Buffer
	if err := run(t.Context(), []string{"-kubeconfig", kcPath, "-dir", dir}, &out); err != nil {
		t.Fatalf("run: %v\n%s", err, out.String())
	}
	for _, want := range []string{
		"[apply]", "[done]",
		"endpoint web tcp://web.rigging-shop.svc:3000",
		"status migrate completed", "status web ready 1/1",
		"service web [Deployment/web",
		"down",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the output does not say %q:\n%s", want, out.String())
		}
	}

	if err := run(t.Context(), []string{"-dir", dir}, &out); err == nil {
		t.Error("no kubeconfig was accepted")
	}
}
