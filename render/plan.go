// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package render

import (
	"encoding/json"
	"slices"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/blairham/k8s-rigging/identity"
)

// Readiness is how apply knows a unit is done.
type Readiness string

// The readiness rules.
const (
	// ReadyRollout waits for a Deployment or StatefulSet to have every
	// desired replica updated and ready.
	ReadyRollout Readiness = "rollout"
	// ReadyComplete waits for a Job to succeed.
	ReadyComplete Readiness = "complete"
	// ReadyEstablished waits for a CustomResourceDefinition to be served.
	ReadyEstablished Readiness = "established"
	// ReadyExists is done once every object is applied.
	ReadyExists Readiness = "exists"
)

// Plan is an environment's whole desired state: what apply makes real. Its
// fields are reached through accessors and its serialized form is stable,
// so its internals can change without breaking callers.
type Plan struct {
	identity  identity.Identity
	env       identity.Env
	clusterID string
	namespace string
	images    []string
	more      []string // the services' other namespaces, sorted
	workload  []Unit
	host      []Unit
	layered   bool
}

// Unit is one service's objects, or one extension contribution's, applied
// together and waited on with one readiness rule.
type Unit struct {
	name       string
	service    string
	readiness  Readiness
	objects    []*unstructured.Unstructured
	timeout    time.Duration
	level      int
	rerunnable bool
}

// ClusterID is the cluster the plan was made for. Applying it to another
// cluster is refused.
func (p *Plan) ClusterID() string { return p.clusterID }

// Namespace is the environment's namespace in its own cluster.
func (p *Plan) Namespace() string { return p.namespace }

// Namespaces are every namespace the environment's objects go in: its own
// first, then the ones its services name, sorted.
func (p *Plan) Namespaces() []string { return append([]string{p.namespace}, p.more...) }

// Env names the environment.
func (p *Plan) Env() identity.Env { return p.env }

// Identity is who applies the plan.
func (p *Plan) Identity() identity.Identity { return p.identity }

// Layered reports whether the environment runs in a cluster layered on a
// host, so the host scope applies there.
func (p *Plan) Layered() bool { return p.layered }

// Images are the image references the plan runs, sorted. Every one must be
// pullable before the plan is applied.
func (p *Plan) Images() []string { return slices.Clone(p.images) }

// Units returns a scope's units in apply order: by level, then by name.
// Each is a copy.
func (p *Plan) Units(scope identity.Scope) []Unit {
	src := p.workload
	if scope == identity.ScopeHost {
		src = p.host
	}
	out := make([]Unit, len(src))
	for i, u := range src {
		out[i] = u.clone()
	}
	return out
}

func (u Unit) clone() Unit {
	c := u
	c.objects = make([]*unstructured.Unstructured, len(u.objects))
	for i, o := range u.objects {
		c.objects[i] = o.DeepCopy()
	}
	return c
}

// Name names the unit: the service's name, or an extension's unit name.
func (u Unit) Name() string { return u.name }

// Service is the service the unit belongs to; empty for an extension's own
// unit.
func (u Unit) Service() string { return u.service }

// Level is the dependency level the unit is applied at.
func (u Unit) Level() int { return u.level }

// Readiness is how apply knows the unit is done.
func (u Unit) Readiness() Readiness { return u.readiness }

// Timeout bounds the wait for readiness.
func (u Unit) Timeout() time.Duration { return u.timeout }

// Rerunnable means a changed object is deleted and created again instead of
// updated: a Job's template cannot change in place.
func (u Unit) Rerunnable() bool { return u.rerunnable }

// Objects returns copies of the unit's objects, in apply order.
func (u Unit) Objects() []*unstructured.Unstructured { return u.clone().objects }

type unitJSON struct {
	Name       string           `json:"name"`
	Service    string           `json:"service,omitempty"`
	Readiness  Readiness        `json:"readiness"`
	Timeout    string           `json:"timeout"`
	Objects    []map[string]any `json:"objects"`
	Level      int              `json:"level"`
	Rerunnable bool             `json:"rerunnable,omitempty"`
}

// MarshalJSON writes the plan's stable form, used for diff, dry runs and
// goldens. Map keys are sorted, so the same plan always gives the same
// bytes.
func (p *Plan) MarshalJSON() ([]byte, error) {
	units := func(us []Unit) []unitJSON {
		out := make([]unitJSON, 0, len(us))
		for _, u := range us {
			objs := make([]map[string]any, 0, len(u.objects))
			for _, o := range u.objects {
				objs = append(objs, o.Object)
			}
			out = append(out, unitJSON{
				Name: u.name, Service: u.service, Level: u.level, Readiness: u.readiness,
				Timeout: u.timeout.String(), Rerunnable: u.rerunnable, Objects: objs,
			})
		}
		return out
	}
	return json.Marshal(struct {
		Env       identity.Env `json:"env"`
		ClusterID string       `json:"clusterID"`
		Namespace string       `json:"namespace"`
		More      []string     `json:"serviceNamespaces,omitempty"`
		Images    []string     `json:"images"`
		Workload  []unitJSON   `json:"workload"`
		Host      []unitJSON   `json:"host"`
		Layered   bool         `json:"layered"`
	}{
		ClusterID: p.clusterID, Namespace: p.namespace, More: p.more, Images: p.images,
		Workload: units(p.workload), Host: units(p.host), Env: p.env, Layered: p.layered,
	})
}
