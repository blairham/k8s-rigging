// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack_test

import (
	"encoding/json"
	"errors"
	"flag"
	"os"
	"reflect"
	"strings"
	"testing"

	spec "github.com/blairham/stack-spec/stack"

	"github.com/blairham/k8s-rigging/capability"
	"github.com/blairham/k8s-rigging/identity"
	"github.com/blairham/k8s-rigging/stack"
)

var update = flag.Bool("update", false, "rewrite golden files")

// ports is a PortAssignment for tests: "service/port" -> host port.
type ports map[string]int

func (p ports) HostPort(service, port string) (int, bool) {
	h, ok := p[service+"/"+port]
	return h, ok
}

func fullCaps() capability.Capabilities {
	return capability.Capabilities{
		IngressClass: "nginx",
		NodeGroups:   []capability.NodeGroup{{Name: "general", Labels: map[string]string{"pool": "general"}}},
	}
}

// TestResolveFull resolves the full fixture and compares the result, as
// JSON, with a golden file: names, levels, host ports, expanded tokens.
func TestResolveFull(t *testing.T) {
	s, err := stack.Load(t.Context(), stack.LoadOptions{Root: os.DirFS("testdata/full")})
	if err != nil {
		t.Fatal(err)
	}
	spec, err := stack.Resolve(s, stack.ResolveInput{
		Env:          identity.Env{Name: "demo", Owner: "alice"},
		Capabilities: fullCaps(),
		Ports:        ports{"db/pg": 15432, "web/3000": 13000},
	})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]any{
		"namespace": spec.Namespace,
		"context":   spec.Context,
		"isolation": spec.Isolation,
		"levels":    spec.Levels,
		"services":  summarize(spec),
	}
	data, err := json.MarshalIndent(got, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, '\n')
	const path = "testdata/full/resolved.golden.json"
	if *update {
		if werr := os.WriteFile(path, data, 0o600); werr != nil {
			t.Fatal(werr)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != string(want) {
		t.Errorf("resolved spec differs from %s:\n%s", path, data)
	}
}

// summarize keeps the resolved fields, leaving out the model and settings
// that Resolve passes through unchanged.
func summarize(s *stack.Spec) map[string]any {
	out := map[string]any{}
	for name, svc := range s.Services {
		hosts := make([]string, 0, len(svc.Expose))
		for _, e := range svc.Expose {
			hosts = append(hosts, e.Host+e.Path)
		}
		ps := map[string]int{}
		for _, p := range svc.Ports {
			ps[p.Key] = p.Host
		}
		group := ""
		if svc.NodeGroup != nil {
			group = svc.NodeGroup.Name
		}
		out[name] = map[string]any{
			"level": svc.Level, "env": svc.Environment, "ports": ps, "expose": hosts, "nodeGroup": group,
		}
	}
	return out
}

func TestResolveExpandsTokens(t *testing.T) {
	s := load(t, "services:\n  web:\n    image: w\n    ports: [{container: 80, name: http}]\n"+
		"    environment:\n      NS: ${rigging:namespace}\n      WHO: ${rigging:owner}@${rigging:environment}\n      APP: ${HOME}\n"+
		"    kubernetes:\n      expose: [{port: http, host: \"web-${rigging:environment}.example.dev\"}]\n")
	got, err := stack.Resolve(s, stack.ResolveInput{
		Env: identity.Env{Name: "Feature_1", Owner: "bob"}, Capabilities: fullCaps(),
	})
	if err != nil {
		t.Fatal(err)
	}
	web := got.Services["web"]
	want := map[string]string{"NS": "rigging-feature-1-bob", "WHO": "bob@feature-1", "APP": "${HOME}"}
	if !reflect.DeepEqual(web.Environment, want) {
		t.Errorf("Environment = %v", web.Environment)
	}
	if h := web.Expose[0].Host; h != "web-feature-1.example.dev" {
		t.Errorf("host = %q", h)
	}
}

func TestResolveIsPure(t *testing.T) {
	s, err := stack.Load(t.Context(), stack.LoadOptions{Root: os.DirFS("testdata/full")})
	if err != nil {
		t.Fatal(err)
	}
	before, err := json.Marshal(s.Services)
	if err != nil {
		t.Fatal(err)
	}
	beforeModel := s.Model.Services["api"].Environment
	in := stack.ResolveInput{Env: identity.Env{Name: "demo"}, Capabilities: fullCaps(), Ports: ports{"db/pg": 15432}}
	a, err := stack.Resolve(s, in)
	if err != nil {
		t.Fatal(err)
	}
	b, err := stack.Resolve(s, in)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(a, b) {
		t.Error("two resolutions of the same input differ")
	}
	after, err := json.Marshal(s.Services)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) || !reflect.DeepEqual(beforeModel, s.Model.Services["api"].Environment) {
		t.Error("Resolve changed its input")
	}
}

func TestResolveProblems(t *testing.T) {
	s := load(t, "services:\n"+
		"  web:\n    image: w\n    ports: [{container: 80, host: 8080}, {container: 81}]\n"+
		"    kubernetes:\n      nodeGroup: gpu\n      expose: [{port: \"81\", host: \"${rigging:owner}.example.dev\"}]\n")
	_, err := stack.Resolve(s, stack.ResolveInput{
		Env: identity.Env{Name: "demo"}, Ports: ports{"web/81": 70000},
	})
	var ve *spec.ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("got %v, want a *spec.ValidationError", err)
	}
	got := make([]string, 0, len(ve.Problems))
	for _, p := range ve.Problems {
		got = append(got, p.String())
	}
	want := []string{
		"services.web.ports[0]: host port 8080 was asked for but not assigned",
		"services.web.ports[1]: host port 70000 is out of range",
		"services.web.kubernetes.expose: the cluster serves no Ingress",
		`services.web.kubernetes.expose[0].host: ".example.dev" is not a DNS name`,
		`services.web.kubernetes.nodeGroup: the cluster offers no node group "gpu"`,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestResolveRefuses(t *testing.T) {
	if _, err := stack.Resolve(nil, stack.ResolveInput{}); !errors.Is(err, stack.ErrNilModel) {
		t.Errorf("nil stack: %v", err)
	}
	s := load(t, "services:\n  web: {image: w}\n")
	var ce *capability.Error
	if _, err := stack.Resolve(s, stack.ResolveInput{
		Env: identity.Env{Name: "demo"}, Capabilities: capability.Capabilities{LoadBalancer: "magic"},
	}); !errors.As(err, &ce) {
		t.Errorf("bad capabilities: %v", err)
	}
	var ve *spec.ValidationError
	if _, err := stack.Resolve(s, stack.ResolveInput{Env: identity.Env{Name: "--"}}); !errors.As(err, &ve) {
		t.Errorf("unnamed environment: %v", err)
	}
}

// TestResolveCycle builds a cyclic model in code, which loading would
// refuse, to show Resolve reports it rather than recursing forever.
func TestResolveCycle(t *testing.T) {
	s := &stack.Stack{Model: &spec.Stack{Services: map[string]spec.Service{
		"a": {Image: "a", DependsOn: map[string]spec.Dependency{"b": {}}},
		"b": {Image: "b", DependsOn: map[string]spec.Dependency{"a": {}}},
	}}}
	_, err := stack.Resolve(s, stack.ResolveInput{Env: identity.Env{Name: "demo"}})
	if err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("got %v, want a cycle problem", err)
	}
}

func TestTokensAtLoad(t *testing.T) {
	doc := "services:\n  web:\n    image: w\n    ports: [80]\n" +
		"    environment: {A: \"${rigging:nope}\", B: \"${rigging:namespace\", C: \"${other:x}\"}\n" +
		"    kubernetes:\n      expose: [{port: \"80\", host: \"${rigging:zone}.example.dev\"}]\n"
	got := problems(t, doc, identity.Identity{})
	want := []string{
		`services.web.environment.A: unknown token "${rigging:nope}"; the tokens are ${rigging:environment}, ${rigging:namespace}, ${rigging:owner}`,
		`services.web.environment.B: the token starting "${rigging:" has no closing '}'`,
		`7:35: services.web.kubernetes.expose[0].host: unknown token "${rigging:zone}"; the tokens are ${rigging:environment}, ${rigging:namespace}, ${rigging:owner}`,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestPortKey(t *testing.T) {
	for _, tt := range []struct {
		want string
		port spec.Port
	}{
		{port: spec.Port{Name: "http", Container: 80}, want: "http"},
		{port: spec.Port{Container: 80}, want: "80"},
		{port: spec.Port{Container: 53, Protocol: spec.UDP}, want: "53/udp"},
	} {
		if got := stack.PortKey(tt.port); got != tt.want {
			t.Errorf("PortKey(%+v) = %q, want %q", tt.port, got, tt.want)
		}
	}
}

// TestResolveServiceNamespace: a namespace a service names is prefixed with
// the environment's on a shared cluster, used as written with a control
// plane of its own, and the environment's own when it names none.
func TestResolveServiceNamespace(t *testing.T) {
	const doc = "services:\n  web:\n    image: w\n    kubernetes: {namespace: front}\n" +
		"  api:\n    image: a\n    kubernetes: {namespace: back}\n" +
		"  db:\n    image: d\n    kubernetes: {namespace: back}\n" +
		"  cache:\n    image: c\n"
	for _, tc := range []struct {
		want      map[string]string
		isolation string
		caps      capability.Capabilities
	}{
		{want: map[string]string{
			"web": "rigging-demo-front", "api": "rigging-demo-back", "db": "rigging-demo-back", "cache": "rigging-demo",
		}},
		{isolation: "kubernetes: {isolation: dedicated}\n", caps: capability.Capabilities{Layered: true}, want: map[string]string{
			"web": "front", "api": "back", "db": "back", "cache": "rigging-demo",
		}},
	} {
		got, err := stack.Resolve(
			load(t, tc.isolation+doc),
			stack.ResolveInput{Env: identity.Env{Name: "demo"}, Capabilities: tc.caps},
		)
		if err != nil {
			t.Fatal(err)
		}
		for svc, ns := range tc.want {
			if g := got.ServiceNamespace(svc); g != ns {
				t.Errorf("%q: %s in %q, want %q", tc.isolation, svc, g, ns)
			}
		}
		wantAll := []string{"rigging-demo", tc.want["api"], tc.want["web"]}
		if all := got.Namespaces(); !reflect.DeepEqual(all, wantAll) {
			t.Errorf("%q: Namespaces = %v, want %v", tc.isolation, all, wantAll)
		}
	}
}

// TestResolveServiceNamespaceTooLong: a prefixed namespace past 63
// characters is a problem at resolve, where the prefix is known.
func TestResolveServiceNamespaceTooLong(t *testing.T) {
	s := load(t, "services:\n  web:\n    image: w\n    kubernetes: {namespace: "+strings.Repeat("n", 51)+"}\n")
	_, err := stack.Resolve(s, stack.ResolveInput{Env: identity.Env{Name: "demo"}})
	if err == nil ||
		!strings.Contains(err.Error(), "services.web.kubernetes.namespace: the namespace \"rigging-demo-nnn") {
		t.Errorf("got %v", err)
	}
}

// TestResolveNamespaceInput: a namespace given to Resolve replaces the one
// the identity derives, for the environment and its services.
func TestResolveNamespaceInput(t *testing.T) {
	s := load(t, "services:\n  web:\n    image: w\n  db:\n    image: d\n    kubernetes: {namespace: data}\n")
	sp, err := stack.Resolve(s, stack.ResolveInput{Env: identity.Env{Name: "demo", Owner: "ann"}, Namespace: "team-demo"})
	if err != nil {
		t.Fatal(err)
	}
	if sp.Namespace != "team-demo" || sp.ServiceNamespace("web") != "team-demo" ||
		sp.ServiceNamespace("db") != "team-demo-data" {
		t.Errorf("namespaces = %q, %q, %q", sp.Namespace, sp.ServiceNamespace("web"), sp.ServiceNamespace("db"))
	}
	if _, err := stack.Resolve(
		s,
		stack.ResolveInput{Env: identity.Env{Name: "demo"}, Namespace: "Not_A_Name"},
	); err == nil {
		t.Error("an invalid namespace resolved")
	}
}
