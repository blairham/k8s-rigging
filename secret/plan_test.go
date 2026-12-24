// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package secret_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"reflect"
	"strings"
	"testing"
	"testing/cryptotest"
	"testing/fstest"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/blairham/k8s-rigging/capability"
	"github.com/blairham/k8s-rigging/identity"
	"github.com/blairham/k8s-rigging/secret"
	"github.com/blairham/k8s-rigging/stack"
)

// cluster is a fake Reader over a map of Secrets by name.
type cluster map[string]*corev1.Secret

func (c cluster) Secret(_ context.Context, _, name string) (*corev1.Secret, error) {
	return c[name], nil
}

type clock time.Time

func (c clock) Now() time.Time { return time.Time(c) }

func epoch() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) }

func deps(c cluster, now time.Time) secret.Deps {
	return secret.Deps{
		Reader: c,
		Clock:  clock(now),
		Rand:   rand.NewChaCha8([32]byte{1}),
		Env: func(name string) (string, bool) {
			v, ok := map[string]string{"API_TOKEN": "token-value-not-to-be-printed"}[name]
			return v, ok
		},
	}
}

// external is the Secret the fixture refers to without making it.
func external() *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "shared-upstream"},
		Data:       map[string][]byte{"url": []byte("https://upstream.example.dev")},
	}
}

func fullSpec(t *testing.T) *stack.Spec {
	t.Helper()
	s, err := stack.Load(t.Context(), stack.LoadOptions{Root: os.DirFS("../stack/testdata/full")})
	if err != nil {
		t.Fatal(err)
	}
	spec, err := stack.Resolve(s, stack.ResolveInput{
		Env:          identity.Env{Name: "demo"},
		Capabilities: capability.Capabilities{IngressClass: "nginx", NodeGroups: []capability.NodeGroup{{Name: "general"}}},
		Ports:        hostPorts{},
	})
	if err != nil {
		t.Fatal(err)
	}
	return spec
}

type hostPorts struct{}

func (hostPorts) HostPort(service, _ string) (int, bool) { return 15432, service == "db" }

// applied turns a plan into the cluster it would leave behind.
func applied(p *secret.Set, spec *stack.Spec) cluster {
	c := cluster{"shared-upstream": external()}
	for _, s := range p.Objects(spec.Identity, spec.Env) {
		c[s.Name] = s
	}
	return c
}

func actions(p *secret.Set) map[string]secret.Action {
	out := map[string]secret.Action{}
	for _, i := range p.Infos() {
		out[i.Name] = i.Action
	}
	return out
}

func TestPlanFresh(t *testing.T) {
	cryptotest.SetGlobalRandom(t, 1)
	spec := fullSpec(t)
	p, err := secret.Plan(t.Context(), spec, deps(cluster{"shared-upstream": external()}, epoch()), secret.Options{})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]secret.Action{
		"api-token": secret.Create, "db-password": secret.Create, "rigging-ca": secret.Create,
		"shared-upstream": secret.Keep, "web-tls": secret.Create,
	}
	if got := actions(p); !reflect.DeepEqual(got, want) {
		t.Errorf("actions = %v", got)
	}
	tls, _ := p.Get("web-tls")
	if !reflect.DeepEqual(tls.Keys, []string{"ca.crt", "tls.crt", "tls.key"}) ||
		!reflect.DeepEqual(tls.Consumers, []string{"api", "web"}) {
		t.Errorf("web-tls = %+v", tls)
	}
	objs := applied(p, spec)
	if v := objs["db-password"].Data["value"]; len(v) != 24 ||
		strings.Trim(string(v), "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789") != "" {
		t.Errorf("generated value %q", v)
	}
	if objs["web-tls"].Type != corev1.SecretTypeTLS || objs["web-tls"].Labels[identity.ManagedByLabel] != "rigging" {
		t.Errorf("web-tls object = %+v", objs["web-tls"].ObjectMeta)
	}
	if _, listed := objs["shared-upstream"]; !listed {
		t.Fatal("test setup lost the external secret")
	}
	for _, o := range p.Objects(spec.Identity, spec.Env) {
		if o.Name == "shared-upstream" {
			t.Error("an external Secret is among the objects to apply")
		}
	}
}

// TestPlanIsStable: planning again against what the first plan left gives
// the same data, kept, with the same fingerprints.
func TestPlanIsStable(t *testing.T) {
	cryptotest.SetGlobalRandom(t, 2)
	spec := fullSpec(t)
	first, err := secret.Plan(t.Context(), spec, deps(cluster{"shared-upstream": external()}, epoch()), secret.Options{})
	if err != nil {
		t.Fatal(err)
	}
	later := epoch().Add(10 * 24 * time.Hour)
	second, err := secret.Plan(t.Context(), spec, deps(applied(first, spec), later), secret.Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, i := range second.Infos() {
		if i.Action != secret.Keep {
			t.Errorf("%s: %s, want keep", i.Name, i.Action)
		}
		if f, _ := first.Get(i.Name); f.Fingerprint != i.Fingerprint {
			t.Errorf("%s: fingerprint changed", i.Name)
		}
	}
}

func TestPlanRotates(t *testing.T) {
	cryptotest.SetGlobalRandom(t, 3)
	spec := fullSpec(t)
	first, err := secret.Plan(t.Context(), spec, deps(cluster{"shared-upstream": external()}, epoch()), secret.Options{})
	if err != nil {
		t.Fatal(err)
	}
	c := applied(first, spec)

	// 720h validity: past two thirds of it, the leaf renews; the CA does not.
	late := epoch().Add(500 * time.Hour)
	p, err := secret.Plan(t.Context(), spec, deps(c, late), secret.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if a := actions(p); a["web-tls"] != secret.Replace || a["rigging-ca"] != secret.Keep {
		t.Errorf("late actions = %v", a)
	}

	// The same rotation with only db selected would leave api and web on
	// the old certificate.
	_, err = secret.Plan(t.Context(), spec, deps(c, late), secret.Options{Selection: []string{"db"}})
	var re *secret.RotationError
	if !errors.As(err, &re) || re.Secret != "web-tls" || !reflect.DeepEqual(re.Outside, []string{"api", "web"}) {
		t.Fatalf("got %v, want a rotation error naming api and web", err)
	}

	// A changed env value replaces; a corrupt CA rotates and takes the leaf
	// with it.
	c["rigging-ca"] = c["rigging-ca"].DeepCopy()
	c["rigging-ca"].Data["tls.key"] = []byte("junk")
	d := deps(c, epoch().Add(time.Hour))
	d.Env = func(string) (string, bool) { return "a different value", true }
	p, err = secret.Plan(t.Context(), spec, d, secret.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if a := actions(
		p,
	); a["api-token"] != secret.Replace || a["rigging-ca"] != secret.Replace ||
		a["web-tls"] != secret.Replace {
		t.Errorf("actions after CA corruption = %v", a)
	}
}

func TestPlanRefuses(t *testing.T) {
	cryptotest.SetGlobalRandom(t, 4)
	spec := fullSpec(t)
	foreign := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "db-password"},
		Data:       map[string][]byte{"value": []byte("x")},
	}
	d := deps(cluster{"db-password": foreign}, epoch())
	d.Env = nil
	_, err := secret.Plan(t.Context(), spec, d, secret.Options{})
	var fe *secret.ForeignError
	var me *secret.MissingEnvError
	var mi *secret.MissingError
	if !errors.As(err, &fe) || !errors.As(err, &me) || !errors.As(err, &mi) {
		t.Fatalf("got %v, want foreign, missing env and missing errors together", err)
	}
	if fe.Name != "db-password" || me.Variable != "API_TOKEN" || mi.Name != "shared-upstream" {
		t.Errorf("errors name the wrong secrets: %v", err)
	}

	d = deps(cluster{"db-password": foreign, "shared-upstream": external()}, epoch())
	p, err := secret.Plan(t.Context(), spec, d, secret.Options{Adopt: true})
	if err != nil {
		t.Fatalf("adopting: %v", err)
	}
	if a := actions(p); a["db-password"] != secret.Replace {
		t.Errorf("adopted short value: %s, want replace", a["db-password"])
	}

	if _, err := secret.Plan(t.Context(), nil, d, secret.Options{}); !errors.Is(err, secret.ErrNilSpec) {
		t.Errorf("nil spec: %v", err)
	}
	if _, err := secret.Plan(t.Context(), spec, secret.Deps{}, secret.Options{}); !errors.Is(err, secret.ErrMissingDeps) {
		t.Errorf("no deps: %v", err)
	}
}

// TestPlanNeverPrintsValues formats a plan every way a caller might and
// looks for each secret value in the output.
func TestPlanNeverPrintsValues(t *testing.T) {
	cryptotest.SetGlobalRandom(t, 5)
	spec := fullSpec(t)
	p, err := secret.Plan(t.Context(), spec, deps(cluster{"shared-upstream": external()}, epoch()), secret.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var values []string
	for _, o := range p.Objects(spec.Identity, spec.Env) {
		for _, v := range o.Data {
			values = append(values, string(v))
		}
	}
	values = append(values, string(external().Data["url"]))
	j, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	shown := strings.Join([]string{
		p.String(), fmt.Sprintf("%v", p), fmt.Sprintf("%+v", p), fmt.Sprintf("%#v", p), fmt.Sprint(p), string(j),
		fmt.Sprintf("%+v", p.Infos()),
	}, "\n")
	for _, v := range values {
		if strings.Contains(shown, v) {
			t.Errorf("a secret value appears in the plan's output: %.12q...", v)
		}
	}
	if !strings.Contains(shown, "web-tls") {
		t.Error("the output does not even name the secrets")
	}
}

// namespaced is a fake Reader over Secrets keyed "<namespace>/<name>".
type namespaced map[string]*corev1.Secret

func (c namespaced) Secret(_ context.Context, ns, name string) (*corev1.Secret, error) {
	return c[ns+"/"+name], nil
}

// splitSpec has db in its own namespace, sharing db-password with migrate,
// which stays in the environment's, and app reading an external Secret
// from a namespace of its own.
func splitSpec(t *testing.T) *stack.Spec {
	t.Helper()
	doc := "kubernetes:\n  secrets:\n    db-password: {generate: {length: 24}}\n" +
		"services:\n" +
		"  db:\n    image: d\n    secrets: {PASSWORD: {ref: db-password}}\n    kubernetes: {namespace: data}\n" +
		"  migrate:\n    image: m\n    secrets: {PASSWORD: {ref: db-password}}\n" +
		"  app:\n    image: a\n    secrets: {UPSTREAM: {ref: shared-upstream, key: url}}\n    kubernetes: {namespace: edge}\n"
	s, err := stack.Load(t.Context(), stack.LoadOptions{Root: fstest.MapFS{"stack.yaml": {Data: []byte(doc)}}})
	if err != nil {
		t.Fatal(err)
	}
	spec, err := stack.Resolve(s, stack.ResolveInput{Env: identity.Env{Name: "demo"}})
	if err != nil {
		t.Fatal(err)
	}
	return spec
}

// TestPlanWritesEachConsumersNamespace: a Secret is written, with one set of
// values, to the environment's namespace and every namespace a service that
// uses it lives in, and an external one is looked for where its user is.
func TestPlanWritesEachConsumersNamespace(t *testing.T) {
	spec := splitSpec(t)
	up := external()
	c := namespaced{"rigging-demo-edge/shared-upstream": up}
	p, err := secret.Plan(t.Context(), spec, nsDeps(c), secret.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var where []string
	values := map[string]bool{}
	for _, o := range p.Objects(spec.Identity, spec.Env) {
		if o.Name == "db-password" {
			where = append(where, o.Namespace)
			values[string(o.Data["value"])] = true
		}
	}
	if want := []string{"rigging-demo", "rigging-demo-data"}; !reflect.DeepEqual(where, want) || len(values) != 1 {
		t.Errorf("db-password written to %v with %d values, want %v with one", where, len(values), want)
	}
	if i, _ := p.Get("db-password"); !reflect.DeepEqual(i.Namespaces, []string{"rigging-demo", "rigging-demo-data"}) {
		t.Errorf("db-password info namespaces = %v", i.Namespaces)
	}
	if i, ok := p.Get("shared-upstream"); !ok || !reflect.DeepEqual(i.Namespaces, []string{"rigging-demo-edge"}) {
		t.Errorf("shared-upstream info = %+v", i)
	}
	if _, err := secret.Plan(
		t.Context(),
		spec,
		nsDeps(namespaced{"rigging-demo/shared-upstream": up}),
		secret.Options{},
	); err == nil ||
		!strings.Contains(err.Error(), "rigging-demo-edge") {
		t.Errorf("an external Secret in the wrong namespace: got %v", err)
	}
}

// TestPlanCopiesToANewNamespace: when a copy is missing in one namespace,
// the values of the existing one are kept and written there too.
func TestPlanCopiesToANewNamespace(t *testing.T) {
	spec := splitSpec(t)
	old := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "db-password", Labels: map[string]string{identity.ManagedByLabel: "rigging"}},
		Type:       corev1.SecretTypeOpaque,
		Data:       map[string][]byte{"value": []byte(strings.Repeat("x", 24))},
	}
	c := namespaced{"rigging-demo/db-password": old, "rigging-demo-edge/shared-upstream": external()}
	p, err := secret.Plan(t.Context(), spec, nsDeps(c), secret.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if i, _ := p.Get("db-password"); i.Action != secret.Replace {
		t.Errorf("action = %s, want replace", i.Action)
	}
	for _, o := range p.Objects(spec.Identity, spec.Env) {
		if o.Name == "db-password" && string(o.Data["value"]) != strings.Repeat("x", 24) {
			t.Errorf("%s/db-password was given a new value", o.Namespace)
		}
	}
	c["rigging-demo-data/db-password"] = old
	p, err = secret.Plan(t.Context(), spec, nsDeps(c), secret.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if i, _ := p.Get("db-password"); i.Action != secret.Keep {
		t.Errorf("with both copies: action = %s, want keep", i.Action)
	}
}

func nsDeps(c namespaced) secret.Deps {
	d := deps(cluster{}, epoch())
	d.Reader = c
	return d
}
