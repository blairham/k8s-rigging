// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package capability_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/blairham/k8s-rigging/capability"
)

func TestZeroValueIsPlainCluster(t *testing.T) {
	var c capability.Capabilities
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if c.Layered || c.IngressClass != "" || c.Registry != nil || c.WorkloadIdentity != nil {
		t.Fatalf("zero value offers something: %+v", c)
	}
}

func TestValidate(t *testing.T) {
	good := capability.Capabilities{
		Registry:     &capability.Registry{Push: "localhost:5000", Pull: "registry:5000"},
		LoadBalancer: capability.LoadBalancerProvided,
		IngressClass: "nginx",
		WorkloadIdentity: &capability.WorkloadIdentity{
			Request: capability.IdentityByAssociation, FailMode: capability.FailClosed,
		},
		NodeGroups: []capability.NodeGroup{{Name: "gpu", Labels: map[string]string{"pool": "gpu"}}},
		Layered:    true,
	}
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}

	bad := capability.Capabilities{
		Registry:         &capability.Registry{},
		LoadBalancer:     "magic",
		WorkloadIdentity: &capability.WorkloadIdentity{},
		NodeGroups:       []capability.NodeGroup{{}, {Name: "a"}, {Name: "a"}},
	}
	var e *capability.Error
	if err := bad.Validate(); !errors.As(err, &e) {
		t.Fatalf("got %v, want a *capability.Error", err)
	}
	want := []string{"push host", "load-balancer mode", "request", "fail mode", "no name", "listed twice"}
	if len(e.Problems) != len(want) {
		t.Fatalf("got %q, want %d problems", e.Problems, len(want))
	}
	for i, w := range want {
		if !strings.Contains(e.Problems[i], w) {
			t.Errorf("problem %d = %q, want %q", i, e.Problems[i], w)
		}
	}
}

func TestPullHostAndNodeGroup(t *testing.T) {
	if got := (capability.Registry{Push: "a:1"}).PullHost(); got != "a:1" {
		t.Errorf("PullHost without Pull = %q", got)
	}
	if got := (capability.Registry{Push: "a:1", Pull: "b:2"}).PullHost(); got != "b:2" {
		t.Errorf("PullHost = %q", got)
	}
	c := capability.Capabilities{NodeGroups: []capability.NodeGroup{{Name: "gpu"}}}
	if _, ok := c.NodeGroup("gpu"); !ok {
		t.Error("NodeGroup(gpu) not found")
	}
	if _, ok := c.NodeGroup("cpu"); ok {
		t.Error("NodeGroup(cpu) found")
	}
}
