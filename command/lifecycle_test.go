// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/blairham/k8s-rigging/cluster"
	"github.com/blairham/k8s-rigging/cluster/existing"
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

// TestLifecycle drives every cluster command through the command line,
// against the envtest server, chosen by a project backends.yaml.
func TestLifecycle(t *testing.T) {
	if server == nil {
		t.Skip("KUBEBUILDER_ASSETS is not set: no envtest binaries")
	}
	dir := project(t, map[string]string{
		"stack.yaml":    shopStack,
		"backends.yaml": "backends:\n  here: {cluster: {provider: existing}}\ndefault: here\n",
	})
	kc, err := server.Kubeconfig("envtest")
	if err != nil {
		t.Fatal(err)
	}
	kcPath := filepath.Join(t.TempDir(), "config")
	if err = os.WriteFile(kcPath, kc, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBECONFIG", kcPath)
	sess, err := existing.New(t.Context(), kc, "")
	if err != nil {
		t.Fatal(err)
	}
	c, err := cluster.Connect(t.Context(), sess)
	if err != nil {
		t.Fatal(err)
	}
	kubetest.Controller(t, c.Dynamic, "", kubetest.ControllerOptions{FinalizeNamespaces: true})

	step := func(want int, args ...string) (string, string) {
		t.Helper()
		code, out, errOut := run(t, dir, args...)
		if code != want {
			t.Fatalf("%v: exit %d, want %d\n%s%s", args, code, want, out, errOut)
		}
		return out, errOut
	}
	expect := func(what, text string, wants ...string) {
		t.Helper()
		for _, w := range wants {
			if !strings.Contains(text, w) {
				t.Errorf("%s does not say %q:\n%s", what, w, text)
			}
		}
	}

	out, _ := step(ExitOK, "plan")
	expect(
		"plan",
		out,
		"existing  (backend here)",
		"namespace rigging-shop",
		"Job rigging-shop/migrate",
		"Deployment rigging-shop/web",
	)
	if code, _, _ := run(t, dir, "status"); code != ExitError {
		t.Errorf("status before up: exit %d, want an error", code)
	}

	out, errOut := step(ExitOK, "up")
	expect("up", out, "web  tcp://web.rigging-shop.svc:3000")
	expect("up's progress", errOut, "[apply]", "[done]")

	out, _ = step(ExitOK, "status")
	expect("status", out, "migrate", "completed", "web", "ready", "1/1")

	out, _ = step(ExitOK, "list", "-json")
	var rows []listRow
	if err := json.Unmarshal([]byte(out), &rows); err != nil || len(rows) != 1 || rows[0].Health != "healthy" {
		t.Errorf("list -json = %s (%v)", out, err)
	}

	out, _ = step(ExitOK, "describe", "-env=shop")
	expect(
		"describe",
		out,
		"cluster provider  existing  (backend here)",
		"existing envtest (ID ",
		"Deployment/web",
		"-> tcp://web",
	)

	step(ExitOK, "down", "-env=shop")
	if code, _, errOut := run(t, dir, "status", "-env=shop"); code != ExitError || !strings.Contains(errOut, "not found") {
		t.Errorf("status after down: exit %d\n%s", code, errOut)
	}
	step(ExitOK, "down", "-env=shop") // removing it again succeeds
}
