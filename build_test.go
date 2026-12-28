// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package rigging

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/blairham/stack-spec/engine"
	spec "github.com/blairham/stack-spec/stack"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/blairham/k8s-rigging/capability"
	"github.com/blairham/k8s-rigging/cluster"
	"github.com/blairham/k8s-rigging/image"
)

type plainSession struct{}

func (plainSession) Cluster() engine.Cluster                    { return engine.Cluster{Provider: "test"} }
func (plainSession) Kubeconfig(context.Context) ([]byte, error) { return nil, nil }

func TestBuildIsClaimedOnlyWithABuilder(t *testing.T) {
	for _, tt := range []struct {
		opts Options
		name string
		want bool
	}{
		{name: "none"},
		{name: "builder, no project", opts: Options{Builder: &image.Builder{}}},
		{name: "both", opts: Options{Builder: &image.Builder{}, ProjectDir: "/p"}, want: true},
	} {
		e, err := New(tt.opts)
		if err != nil {
			t.Fatal(err)
		}
		caps := e.Capabilities()
		if caps.Has(engine.FeatureBuild) != tt.want {
			t.Errorf("%s: build claimed = %v", tt.name, !tt.want)
		}
		if !slices.IsSorted(caps.Features) {
			t.Errorf("%s: features not sorted: %v", tt.name, caps.Features)
		}
	}
}

func TestBuiltImagesInThePlan(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "Dockerfile"), []byte("FROM scratch\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := &spec.Stack{Name: "shop", Services: map[string]spec.Service{
		"api": {Build: &spec.Build{}}, "web": {Image: "example.dev/web:1"},
	}}
	tag, err := image.ContentTag(os.DirFS(root), spec.Build{}, "")
	if err != nil {
		t.Fatal(err)
	}
	published := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Namespace: cluster.LocalRegistryNamespace, Name: cluster.LocalRegistryConfigMap},
		Data:       map[string]string{cluster.LocalRegistryKey: "host: localhost:5001\n"},
	}
	for _, tt := range []struct {
		opts    Options
		name    string
		want    string
		objects bool
		err     bool
	}{
		{
			name: "the engine's registry", opts: Options{Registry: &capability.Registry{Push: "push:1", Pull: "pull:2"}},
			want: "pull:2/shop/api:" + tag, objects: true,
		},
		{name: "the cluster's", objects: true, want: "localhost:5001/shop/api:" + tag},
		{name: "in-cluster, planned", opts: Options{InClusterRegistry: true}, want: "localhost:node-port/shop/api:" + tag},
		{name: "none", err: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tt.opts.Builder, tt.opts.ProjectDir = &image.Builder{}, root
			e, nerr := New(tt.opts)
			if nerr != nil {
				t.Fatal(nerr)
			}
			kube := fake.NewClientset()
			if tt.objects {
				kube = fake.NewClientset(published)
			}
			got, ierr := e.images(t.Context(), s, plainSession{}, &cluster.Clients{Kube: kube}, false, nil)
			var nr *NoRegistryError
			switch {
			case tt.err:
				if !errors.As(ierr, &nr) || !slices.Equal(nr.Services, []string{"api"}) ||
					!strings.Contains(ierr.Error(), "in-cluster registry") {
					t.Errorf("err = %v", ierr)
				}
			case ierr != nil:
				t.Fatal(ierr)
			case len(got) != 1 || got["api"] != tt.want:
				t.Errorf("images = %v, want api: %s", got, tt.want)
			}
		})
	}
	// Without a Builder, nothing is built and nothing is asked of the cluster.
	e, err := New(Options{})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := e.images(t.Context(), s, plainSession{}, nil, true, nil); len(got) != 0 || err != nil {
		t.Errorf("no builder: %v, %v", got, err)
	}
}
