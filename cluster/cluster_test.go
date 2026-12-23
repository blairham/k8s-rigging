// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package cluster

import (
	"context"
	"testing"

	"github.com/blairham/stack-spec/engine"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"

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
