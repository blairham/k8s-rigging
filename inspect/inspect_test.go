// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package inspect

import (
	"errors"
	"maps"
	"slices"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynfake "k8s.io/client-go/dynamic/fake"

	"github.com/blairham/k8s-rigging/identity"
)

func object(
	kind, apiVersion, ns, name string,
	labels map[string]string,
	fields map[string]any,
) *unstructured.Unstructured {
	o := &unstructured.Unstructured{Object: map[string]any{"apiVersion": apiVersion, "kind": kind}}
	maps.Copy(o.Object, fields)
	o.SetNamespace(ns)
	o.SetName(name)
	o.SetLabels(labels)
	return o
}

// deployment returns a Deployment of service that wants want replicas and
// has ready of them, fully observed.
func deployment(
	id identity.Identity,
	env identity.Env,
	ns, service string,
	want, ready int64,
) *unstructured.Unstructured {
	l := maps.Clone(id.Labels(env))
	maps.Copy(l, id.SelectorLabels(service))
	o := object("Deployment", "apps/v1", ns, service, l, map[string]any{
		"spec": map[string]any{"replicas": want},
		"status": map[string]any{
			"replicas":          want,
			"updatedReplicas":   want,
			"readyReplicas":     ready,
			"availableReplicas": ready,
		},
	})
	o.SetGeneration(1)
	_ = unstructured.SetNestedField(o.Object, int64(1), "status", "observedGeneration") //nolint:errcheck // a known shape
	return o
}

func namespace(id identity.Identity, env identity.Env, name string) *unstructured.Unstructured {
	return object("Namespace", "v1", "", name, id.Labels(env), nil)
}

func client(objs ...runtime.Object) *dynfake.FakeDynamicClient {
	lists := map[schema.GroupVersionResource]string{}
	for _, k := range kinds() {
		lists[k.r] = k.kind + "List"
	}
	lists[gvr("", "namespaces")] = "NamespaceList"
	return dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), lists, objs...)
}

func TestDescribeAndHealth(t *testing.T) {
	id := identity.Default()
	for _, tt := range []struct {
		name  string
		state State
		want  Health
		web   [2]int64
	}{
		{name: "healthy", web: [2]int64{2, 2}, state: StateReady, want: Healthy},
		{name: "rolling", web: [2]int64{2, 1}, state: StateRunning, want: Degraded},
		{name: "starting", web: [2]int64{1, 0}, state: StatePending, want: Degraded},
		{name: "paused", web: [2]int64{0, 0}, state: StateReady, want: Paused},
	} {
		t.Run(tt.name, func(t *testing.T) {
			env := identity.Env{Name: "shop"}
			ns, err := id.Namespace(env)
			if err != nil {
				t.Fatal(err)
			}
			svc := object("Service", "v1", ns, "web", maps.Clone(id.Labels(env)), map[string]any{"spec": map[string]any{
				"ports": []any{map[string]any{"name": "http", "protocol": "TCP", "port": int64(3000)}},
			}})
			svc.SetLabels(merge(id.Labels(env), map[string]string{id.ServiceLabel(): "web"}))
			// An object of the environment's that is no service's.
			loose := object("Service", "v1", ns, "loose", id.Labels(env), nil)
			dyn := client(namespace(id, env, ns), deployment(id, env, ns, "web", tt.web[0], tt.web[1]), svc, loose)

			got, err := Describe(t.Context(), dyn, id, env)
			if err != nil {
				t.Fatal(err)
			}
			if got.Health != tt.want || len(got.Services) != 1 {
				t.Fatalf("health = %s, services = %+v", got.Health, got.Services)
			}
			s := got.Services[0]
			if s.State != tt.state || s.Replicas != int(tt.web[0]) || s.Ready != int(tt.web[1]) ||
				s.Controller != "Deployment/web" {
				t.Errorf("web = %+v", s)
			}
			if !slices.Equal(s.Objects, []string{"Deployment/web", "Service/web"}) || len(s.Ports) != 1 ||
				s.Ports[0].Port != 3000 {
				t.Errorf("objects %v, ports %+v", s.Objects, s.Ports)
			}
		})
	}
}

func merge(a, b map[string]string) map[string]string {
	out := maps.Clone(a)
	maps.Copy(out, b)
	return out
}

func TestListResidueAndMissing(t *testing.T) {
	id := identity.Default()
	a, b := identity.Env{Name: "a"}, identity.Env{Name: "b", Owner: "alice"}
	nsA, _ := id.Namespace(a) //nolint:errcheck // a valid name
	nsB, _ := id.Namespace(b) //nolint:errcheck // a valid name
	gone := namespace(id, b, nsB)
	now := metav1.Now()
	gone.SetDeletionTimestamp(&now)
	// A namespace no environment owns, which List must not report.
	other := object("Namespace", "v1", "", "default", nil, nil)
	dyn := client(namespace(id, a, nsA), gone, other)

	envs, err := List(
		t.Context(),
		dyn,
		id,
		Options{Foreign: func(l map[string]string) bool { return l[id.OwnerLabel()] == "alice" }},
	)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(envs))
	for _, e := range envs {
		got = append(
			got,
			e.Namespace+" "+e.Env.Name+"/"+e.Env.Owner+" "+string(e.Health)+map[bool]string{true: " foreign"}[e.Foreign],
		)
	}
	want := []string{nsA + " a/ residue", nsB + " b/alice terminating foreign"}
	if !slices.Equal(got, want) {
		t.Errorf("List = %q, want %q", got, want)
	}
	if _, err := Describe(t.Context(), dyn, id, identity.Env{Name: "nope"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("Describe of a missing environment = %v", err)
	}
}
