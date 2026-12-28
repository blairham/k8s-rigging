// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package cluster

import (
	"context"
	"slices"

	providers "github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/stack-spec/engine"

	"github.com/blairham/k8s-rigging/capability"
)

// Session is a cluster-providers session as the engine uses it: an
// engine.Session that is also a [CapabilitySource], so the capabilities the
// provider knows are used rather than rediscovered.
type Session struct {
	s providers.Session
}

// FromProvider adapts a cluster-providers session. Closing the result
// closes s.
func FromProvider(s providers.Session) *Session { return &Session{s: s} }

// Cluster names the cluster.
func (s *Session) Cluster() engine.Cluster { return s.s.Cluster() }

// Kubeconfig returns the session's kubeconfig.
func (s *Session) Kubeconfig(ctx context.Context) ([]byte, error) { return s.s.Kubeconfig(ctx) }

// Close releases what the session holds.
func (s *Session) Close() error { return s.s.Close() }

// Capabilities are the provider's, in this module's type.
func (s *Session) Capabilities(context.Context) (capability.Capabilities, error) {
	return Convert(s.s.Capabilities()), nil
}

// Convert turns cluster-providers' capabilities into this module's. The two
// types carry the same facts.
func Convert(c providers.Capabilities) capability.Capabilities {
	out := capability.Capabilities{
		LoadBalancer:   capability.LoadBalancer(c.LoadBalancer),
		IngressClass:   c.IngressClass,
		Layered:        c.Layered,
		DefaultIngress: c.DefaultIngress,

		StorageClasses:      slices.Clone(c.StorageClasses),
		DefaultStorageClass: c.DefaultStorageClass,
		Zones:               slices.Clone(c.Zones),
	}
	if r := c.Registry; r != nil {
		out.Registry = &capability.Registry{Push: r.Push, Pull: r.Pull}
	}
	if w := c.WorkloadIdentity; w != nil {
		out.WorkloadIdentity = &capability.WorkloadIdentity{
			Request:  capability.IdentityRequest(w.Request),
			FailMode: capability.FailMode(w.FailMode),
		}
	}
	for _, g := range c.NodeGroups {
		labels := make(map[string]string, len(g.Labels))
		for k, v := range g.Labels {
			labels[k] = v
		}
		out.NodeGroups = append(out.NodeGroups, capability.NodeGroup{
			Labels: labels, Name: g.Name, Taints: slices.Clone(g.Taints),
		})
	}
	return out
}
