// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package capability describes what a cluster offers: typed facts a cluster
// provider reports, never guessed from a kube context's name.
//
// Rendering reads [Capabilities] instead of asking which kind of cluster it
// is, so the same stack renders correctly on any cluster that offers what it
// needs, and is refused up front on one that does not.
package capability

import (
	"fmt"
	"slices"
	"strings"
)

// LoadBalancer is how a cluster serves Services of type LoadBalancer.
type LoadBalancer string

// The load-balancer modes.
const (
	// LoadBalancerNone means a LoadBalancer Service never gets an address.
	LoadBalancerNone LoadBalancer = ""
	// LoadBalancerProvided means a controller assigns addresses.
	LoadBalancerProvided LoadBalancer = "provided"
)

// FailMode is what happens to a pod when a cluster's admission component
// for a feature is unavailable.
type FailMode string

// The fail modes.
const (
	// FailClosed means the pod is refused.
	FailClosed FailMode = "closed"
	// FailOpen means the pod is admitted without the feature, silently.
	FailOpen FailMode = "open"
)

// IdentityRequest is how a workload asks for a cloud identity.
type IdentityRequest string

// The ways to request a workload identity.
const (
	// IdentityByAnnotation annotates the ServiceAccount with the role.
	IdentityByAnnotation IdentityRequest = "annotation"
	// IdentityByAssociation needs the provider to associate the
	// ServiceAccount with the role outside the cluster's objects.
	IdentityByAssociation IdentityRequest = "association"
)

// Capabilities are what a cluster offers. The zero value is a plain cluster
// that offers nothing optional.
type Capabilities struct {
	// Registry is where images are pushed for this cluster to pull. Nil
	// means none: images must be in a registry the cluster can already
	// reach, or loaded into its nodes by the provider.
	Registry *Registry
	// WorkloadIdentity is nil when the cluster cannot give a workload a
	// cloud identity.
	WorkloadIdentity *WorkloadIdentity
	// LoadBalancer is how Services of type LoadBalancer are served.
	LoadBalancer LoadBalancer
	// IngressClass is the IngressClass to use. Empty means the cluster
	// serves no Ingress, unless DefaultIngress is set.
	IngressClass string
	// NodeGroups are the groups of nodes a workload can be placed on, by
	// name. Empty means every node is alike.
	NodeGroups []NodeGroup
	// Layered is true when the cluster runs inside a host cluster, such as
	// a virtual cluster, so some objects belong on the host.
	Layered bool
	// DefaultIngress is true when the cluster serves Ingress through its
	// default IngressClass, so an Ingress names no class. It means nothing
	// when IngressClass is set.
	DefaultIngress bool
	// StorageClasses are the StorageClasses a PersistentVolumeClaim may
	// name, sorted. Empty means none.
	StorageClasses []string
	// DefaultStorageClass is the StorageClass a claim that names none
	// gets. Empty means such a claim is never bound.
	DefaultStorageClass string
	// Zones are the zones the cluster's nodes are in, from their
	// topology.kubernetes.io/zone labels, sorted. Empty means no node says.
	Zones []string
}

// ServesIngress reports whether an Ingress can be served on the cluster.
func (c Capabilities) ServesIngress() bool { return c.IngressClass != "" || c.DefaultIngress }

// Registry is an image registry the cluster pulls from.
type Registry struct {
	// Push is the host[:port] to push to from the developer's machine.
	Push string
	// Pull is the host[:port] nodes pull from. Empty means the same as Push.
	Pull string
}

// PullHost returns where nodes pull from.
func (r Registry) PullHost() string {
	if r.Pull == "" {
		return r.Push
	}
	return r.Pull
}

// WorkloadIdentity says how a cluster gives workloads a cloud identity.
type WorkloadIdentity struct {
	// Request is how a workload asks for one.
	Request IdentityRequest
	// FailMode is what happens when the component that injects it is down.
	FailMode FailMode
}

// NodeGroup is a group of alike nodes.
type NodeGroup struct {
	// Labels select the group's nodes.
	Labels map[string]string
	// Name is how a stack names the group.
	Name string
	// Taints a workload must tolerate to land on the group, as
	// "key=value:Effect".
	Taints []string
}

// NodeGroup returns the group named name.
func (c Capabilities) NodeGroup(name string) (NodeGroup, bool) {
	i := slices.IndexFunc(c.NodeGroups, func(g NodeGroup) bool { return g.Name == name })
	if i < 0 {
		return NodeGroup{}, false
	}
	return c.NodeGroups[i], true
}

// Validate reports every inconsistency in c, or nil.
func (c Capabilities) Validate() error {
	var problems []string
	if c.Registry != nil && c.Registry.Push == "" {
		problems = append(problems, "the registry has no push host")
	}
	switch c.LoadBalancer {
	case LoadBalancerNone, LoadBalancerProvided:
	default:
		problems = append(problems, fmt.Sprintf("unknown load-balancer mode %q", c.LoadBalancer))
	}
	if w := c.WorkloadIdentity; w != nil {
		if w.Request != IdentityByAnnotation && w.Request != IdentityByAssociation {
			problems = append(problems, fmt.Sprintf("unknown workload identity request %q", w.Request))
		}
		if w.FailMode != FailClosed && w.FailMode != FailOpen {
			problems = append(problems, fmt.Sprintf("unknown workload identity fail mode %q", w.FailMode))
		}
	}
	seen := map[string]bool{}
	for _, g := range c.NodeGroups {
		switch {
		case g.Name == "":
			problems = append(problems, "a node group has no name")
		case seen[g.Name]:
			problems = append(problems, fmt.Sprintf("node group %q is listed twice", g.Name))
		}
		seen[g.Name] = true
	}
	if len(problems) == 0 {
		return nil
	}
	return &Error{Problems: problems}
}

// Error lists every problem [Capabilities.Validate] found.
type Error struct {
	Problems []string
}

// Error joins the problems.
func (e *Error) Error() string {
	return "capability: " + strings.Join(e.Problems, "; ")
}
