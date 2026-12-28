// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package cluster_test

import (
	"reflect"
	"testing"

	providers "github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/stack-spec/engine"

	"github.com/blairham/k8s-rigging/capability"
	"github.com/blairham/k8s-rigging/cluster"
)

func TestASessionFromAProviderIsAnEngineSessionWithCapabilities(t *testing.T) {
	var s any = cluster.FromProvider(nil)
	if _, ok := s.(engine.Session); !ok {
		t.Error("not an engine.Session")
	}
	if _, ok := s.(cluster.CapabilitySource); !ok {
		t.Error("not a CapabilitySource")
	}
}

func TestConvertCarriesEveryFact(t *testing.T) {
	in := providers.Capabilities{
		Registry: &providers.ImageRegistry{Push: "push.example.dev", Pull: "pull.example.dev"},
		WorkloadIdentity: &providers.WorkloadIdentity{
			Request:  providers.IdentityByAnnotation,
			FailMode: providers.FailClosed,
		},
		LoadBalancer: providers.LoadBalancerProvided,
		IngressClass: "web",
		NodeGroups: []providers.NodeGroup{
			{Name: "api", Labels: map[string]string{"pool": "api"}, Taints: []string{"dedicated=api:NoSchedule"}},
		},
		Layered:             true,
		DefaultIngress:      true,
		StorageClasses:      []string{"fast", "standard"},
		DefaultStorageClass: "standard",
		Zones:               []string{"zone-a", "zone-b"},
	}
	want := capability.Capabilities{
		Registry: &capability.Registry{Push: "push.example.dev", Pull: "pull.example.dev"},
		WorkloadIdentity: &capability.WorkloadIdentity{
			Request:  capability.IdentityByAnnotation,
			FailMode: capability.FailClosed,
		},
		LoadBalancer: capability.LoadBalancerProvided,
		IngressClass: "web",
		NodeGroups: []capability.NodeGroup{
			{Name: "api", Labels: map[string]string{"pool": "api"}, Taints: []string{"dedicated=api:NoSchedule"}},
		},
		Layered:             true,
		DefaultIngress:      true,
		StorageClasses:      []string{"fast", "standard"},
		DefaultStorageClass: "standard",
		Zones:               []string{"zone-a", "zone-b"},
	}
	got := cluster.Convert(in)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Convert =\n%+v\nwant\n%+v", got, want)
	}
	in.NodeGroups[0].Labels["pool"] = "changed"
	in.NodeGroups[0].Taints[0] = "changed"
	if got.NodeGroups[0].Labels["pool"] != "api" || got.NodeGroups[0].Taints[0] != "dedicated=api:NoSchedule" {
		t.Error("the result shares the input's maps or slices")
	}
	if !reflect.DeepEqual(cluster.Convert(providers.Capabilities{}), capability.Capabilities{}) {
		t.Error("nothing offered did not convert to nothing offered")
	}
}

// TestTheTwoTypesHaveTheSameFields fails when either type gains a field,
// so Convert cannot silently drop a new fact.
func TestTheTwoTypesHaveTheSameFields(t *testing.T) {
	for _, pair := range [][2]reflect.Type{
		{reflect.TypeFor[providers.Capabilities](), reflect.TypeFor[capability.Capabilities]()},
		{reflect.TypeFor[providers.ImageRegistry](), reflect.TypeFor[capability.Registry]()},
		{reflect.TypeFor[providers.WorkloadIdentity](), reflect.TypeFor[capability.WorkloadIdentity]()},
		{reflect.TypeFor[providers.NodeGroup](), reflect.TypeFor[capability.NodeGroup]()},
	} {
		a, b := pair[0], pair[1]
		if a.NumField() != b.NumField() {
			t.Errorf("%s has %d fields, %s %d", a, a.NumField(), b, b.NumField())
			continue
		}
		for i := range a.NumField() {
			if _, ok := b.FieldByName(a.Field(i).Name); !ok {
				t.Errorf("%s.%s has no counterpart in %s", a, a.Field(i).Name, b)
			}
		}
	}
}
