// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package identity_test

import (
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/blairham/k8s-rigging/identity"
)

var update = flag.Bool("update", false, "rewrite the naming contract golden file")

// contractEnvs exercise every branch of the namespace formula: no owner, an
// owner, an owner over the cap, characters to sanitize, and names long
// enough to be cut and hashed.
func contractEnvs() []identity.Env {
	return []identity.Env{
		{Name: "web"},
		{Name: "demo", Owner: "alice"},
		{Name: "Feature_Branch.42", Owner: "Bob Smith"},
		{Name: "api", Owner: "a-very-long-owner-name-that-is-cut"},
		{Name: strings.Repeat("long-environment-name-", 4), Owner: "carol"},
		{Name: strings.Repeat("long-environment-name-", 4) + "b", Owner: "carol"},
	}
}

// renderContract writes every name the contract derives for id, one per
// line, in a fixed order.
func renderContract(id identity.Identity) string {
	var b strings.Builder
	fmt.Fprintf(&b, "identity name=%q domain=%q part-of=%q\n", id.Name, id.Domain, id.PartOf)
	fmt.Fprintf(&b, "  field-manager %s\n", id.FieldManager())
	fmt.Fprintf(&b, "  label environment %s\n", id.EnvironmentLabel())
	fmt.Fprintf(&b, "  label owner %s\n", id.OwnerLabel())
	fmt.Fprintf(&b, "  label service %s\n", id.ServiceLabel())
	fmt.Fprintf(&b, "  label level %s\n", id.LevelLabel())
	fmt.Fprintf(&b, "  annotation content-hash %s\n", id.ContentHashAnnotation())
	fmt.Fprintf(&b, "  annotation owned-namespace %s\n", id.OwnedNamespaceAnnotation())
	fmt.Fprintf(&b, "  selector web %v\n", sorted(id.SelectorLabels("web")))
	fmt.Fprintf(&b, "  applyset tooling %s\n", id.ApplySetTooling())
	fmt.Fprintf(&b, "  ca secret %s\n", id.CASecretName())
	for _, scope := range []identity.Scope{identity.ScopeWorkload, identity.ScopeHost} {
		parent := id.ApplySetParentName(scope)
		fmt.Fprintf(&b, "  applyset %s parent=%s id(ns=demo)=%s\n", scope, parent, id.ApplySetID(parent, "demo"))
	}
	for _, env := range contractEnvs() {
		ns, err := id.Namespace(env)
		if err != nil {
			ns = "error: " + err.Error()
		}
		fmt.Fprintf(&b, "  env name=%q owner=%q\n", env.Name, env.Owner)
		fmt.Fprintf(&b, "    namespace %s (%d)\n", ns, len(ns))
		fmt.Fprintf(&b, "    context %s\n", id.ContextName(env))
		fmt.Fprintf(&b, "    labels %v\n", sorted(id.Labels(env)))
	}
	return b.String()
}

func sorted(m map[string]string) string {
	parts := make([]string, 0, len(m))
	for _, k := range slices.Sorted(maps.Keys(m)) {
		parts = append(parts, k+"="+m[k])
	}
	return strings.Join(parts, ",")
}

// TestNamingContract pins every derived name. A difference here is a change
// of the naming contract, which breaks running environments: bump
// ContractVersion and rewrite the golden file with -update only on purpose.
func TestNamingContract(t *testing.T) {
	var b strings.Builder
	fmt.Fprintf(&b, "naming contract v%s\n", identity.ContractVersion)
	fmt.Fprintf(&b, "hash(\"\")=%s hash(\"a\",\"b\")=%s hash(\"ab\")=%s\n",
		identity.Hash(nil), identity.Hash([]byte("a"), []byte("b")), identity.Hash([]byte("ab")))
	b.WriteString(renderContract(identity.Default()))
	b.WriteString(renderContract(identity.Identity{Name: "acme", Domain: "example.dev", PartOf: "platform"}))
	got := b.String()

	path := filepath.Join("testdata", "contract-v"+identity.ContractVersion+".golden")
	if *update {
		if err := os.WriteFile(path, []byte(got), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("the naming contract changed; diff the output against %s:\n%s", path, got)
	}
}

func TestNamespaceFitsALabel(t *testing.T) {
	ids := []identity.Identity{
		identity.Default(),
		{Name: strings.Repeat("a", identity.MaxNameLength), Domain: "example.dev"},
	}
	for _, id := range ids {
		for _, env := range contractEnvs() {
			ns, err := id.Namespace(env)
			if err != nil {
				t.Fatalf("%v %v: %v", id, env, err)
			}
			if len(ns) > 63 || strings.HasSuffix(ns, "-") || strings.Contains(ns, "--") {
				t.Errorf("%v %v: namespace %q is not a clean DNS label", id, env, ns)
			}
			if o := env.Owner; o != "" && !strings.Contains(ns, strings.ToLower(o[:3])) {
				t.Errorf("%v %v: namespace %q lost the owner", id, env, ns)
			}
		}
	}
}

func TestLongNamesStayApart(t *testing.T) {
	envs := contractEnvs()
	a, b := envs[len(envs)-2], envs[len(envs)-1]
	id := identity.Default()
	nsA, _ := id.Namespace(a)
	nsB, _ := id.Namespace(b)
	if nsA == nsB {
		t.Fatalf("two long environments share namespace %q", nsA)
	}
}

func TestNamespaceRefuses(t *testing.T) {
	var envErr *identity.EnvError
	if _, err := identity.Default().Namespace(identity.Env{Name: "--"}); !errors.As(err, &envErr) {
		t.Errorf("a name without letters: got %v, want an *EnvError", err)
	}
	var idErr *identity.Error
	bad := identity.Identity{Name: strings.Repeat("a", 40), Domain: "example.dev"}
	if _, err := bad.Namespace(identity.Env{Name: "web"}); !errors.As(err, &idErr) {
		t.Errorf("an identity over the name cap: got %v, want an *identity.Error", err)
	}
}

func TestHashSeparatesParts(t *testing.T) {
	if identity.Hash([]byte("a"), []byte("b")) == identity.Hash([]byte("ab")) {
		t.Fatal("hash(a, b) == hash(ab): parts are not length-prefixed")
	}
}
