// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package cluster

import (
	"context"
	"io"
	"testing"

	"github.com/blairham/stack-spec/engine"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"

	"github.com/blairham/k8s-rigging/capability"
)

func class(name string, isDefault bool) *networkingv1.IngressClass {
	ic := &networkingv1.IngressClass{ObjectMeta: metav1.ObjectMeta{Name: name}}
	if isDefault {
		ic.Annotations = map[string]string{DefaultIngressClassAnnotation: "true"}
	}
	return ic
}

func TestDiscoverIngressClass(t *testing.T) {
	for _, tt := range []struct {
		name    string
		want    string
		classes []runtime.Object
	}{
		{name: "none", want: ""},
		{name: "only one", want: "nginx", classes: []runtime.Object{class("nginx", false)}},
		{name: "two, no default", want: "", classes: []runtime.Object{class("a", false), class("b", false)}},
		{name: "the default", want: "b", classes: []runtime.Object{class("a", false), class("b", true)}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			caps, err := Discover(t.Context(), &Clients{Kube: fake.NewClientset(tt.classes...)})
			if err != nil {
				t.Fatal(err)
			}
			if caps.IngressClass != tt.want {
				t.Errorf("IngressClass = %q, want %q", caps.IngressClass, tt.want)
			}
		})
	}
}

func hosting(data string) *corev1.ConfigMap {
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Namespace: LocalRegistryNamespace, Name: LocalRegistryConfigMap},
		Data:       map[string]string{LocalRegistryKey: data},
	}
}

func TestLocalRegistry(t *testing.T) {
	for _, tt := range []struct {
		want    *capability.Registry
		name    string
		objects []runtime.Object
		err     bool
	}{
		{name: "none published"},
		{
			name:    "kind's",
			objects: []runtime.Object{hosting("host: \"localhost:5001\"\nhostFromContainerRuntime: \"kind-registry:5000\"\nhelp: https://example.dev\n")},
			want:    &capability.Registry{Push: "localhost:5001", Pull: "kind-registry:5000"},
		},
		{
			name:    "one host for both",
			objects: []runtime.Object{hosting("host: localhost:5000\n")},
			want:    &capability.Registry{Push: "localhost:5000"},
		},
		{name: "no host", objects: []runtime.Object{hosting("help: x\n")}},
		{name: "not YAML", objects: []runtime.Object{hosting("host: [\n")}, err: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := LocalRegistry(t.Context(), fake.NewClientset(tt.objects...))
			if (err != nil) != tt.err {
				t.Fatalf("err = %v", err)
			}
			if (got == nil) != (tt.want == nil) || got != nil && *got != *tt.want {
				t.Errorf("LocalRegistry = %+v, want %+v", got, tt.want)
			}
		})
	}
	// Discover and a session that knows no registry both read it; a
	// session's own registry wins.
	c := &Clients{Kube: fake.NewClientset(hosting("host: localhost:5001\n"))}
	caps, err := Discover(t.Context(), c)
	if err != nil || caps.Registry == nil || caps.Registry.Push != "localhost:5001" {
		t.Errorf("Discover: %+v, %v", caps.Registry, err)
	}
	caps, err = Capabilities(t.Context(), sourced{session{caps: &capability.Capabilities{}}}, c)
	if err != nil || caps.Registry == nil || caps.Registry.Push != "localhost:5001" {
		t.Errorf("a session without one: %+v, %v", caps.Registry, err)
	}
	own := &capability.Capabilities{Registry: &capability.Registry{Push: "own:5000"}}
	caps, err = Capabilities(t.Context(), sourced{session{caps: own}}, c)
	if err != nil || caps.Registry.Push != "own:5000" {
		t.Errorf("a session's own: %+v, %v", caps.Registry, err)
	}
}

type session struct {
	caps *capability.Capabilities
	id   string
}

func (s session) Cluster() engine.Cluster                  { return engine.Cluster{Provider: "test", ID: s.id} }
func (session) Kubeconfig(context.Context) ([]byte, error) { return nil, nil }

type sourced struct{ session }

func (s sourced) Capabilities(context.Context) (capability.Capabilities, error) { return *s.caps, nil }

func TestSessionAnswersFirst(t *testing.T) {
	c := &Clients{Kube: fake.NewClientset(
		class("discovered", true),
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: metav1.NamespaceSystem, UID: "uid-1"}},
	)}
	said := &capability.Capabilities{IngressClass: "said"}
	for _, tt := range []struct {
		sess  engine.Session
		name  string
		class string
		id    string
	}{
		{name: "plain", sess: session{}, class: "discovered", id: "uid-1"},
		{name: "knows", sess: sourced{session{caps: said, id: "given"}}, class: "said", id: "given"},
	} {
		caps, err := Capabilities(t.Context(), tt.sess, c)
		if err != nil {
			t.Fatal(err)
		}
		id, err := ID(t.Context(), tt.sess, c)
		if err != nil {
			t.Fatal(err)
		}
		if caps.IngressClass != tt.class || id != tt.id {
			t.Errorf("%s: class %q, id %q", tt.name, caps.IngressClass, id)
		}
	}
}

// TestNewClientsKeepsOffTheStreams: the clients drop the API server's
// warnings, which client-go would log to standard error, unless the caller
// chose a handler, and the caller's config is left as it was.
func TestNewClientsKeepsOffTheStreams(t *testing.T) {
	cfg := &rest.Config{Host: "https://example.dev"}
	c, err := NewClients(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := c.Config.WarningHandler.(rest.NoWarnings); !ok || c.Config.QPS != defaultQPS {
		t.Errorf("handler %T, QPS %v", c.Config.WarningHandler, c.Config.QPS)
	}
	if cfg.WarningHandler != nil || cfg.QPS != 0 {
		t.Error("the caller's config was changed")
	}
	own := rest.NewWarningWriter(io.Discard, rest.WarningWriterOptions{})
	c, err = NewClients(&rest.Config{Host: "https://example.dev", WarningHandler: own})
	if err != nil {
		t.Fatal(err)
	}
	if c.Config.WarningHandler != own {
		t.Error("the caller's handler was replaced")
	}
}
