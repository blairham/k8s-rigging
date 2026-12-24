// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package render turns a resolved stack into a [Plan]: every object an
// environment needs, grouped into units with their readiness rules, in two
// scopes (the environment's own cluster, and the host under it when it is
// layered).
//
// Render is pure. It reads a [stack.Spec], a [secret.Set] for the
// fingerprints that roll pods, the image references to run, and the
// extensions that contribute objects of their own. It never talks to a
// cluster, and the same inputs give the same plan, byte for byte.
package render

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"

	spec "github.com/blairham/stack-spec/stack"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/blairham/k8s-rigging/identity"
	"github.com/blairham/k8s-rigging/secret"
	"github.com/blairham/k8s-rigging/stack"
)

// Extension adds objects the core does not know about, such as an
// organization's own resources. It contributes; it never changes what the
// core rendered.
type Extension interface {
	// NewSettings returns a pointer to the extension's zero settings: the
	// loader decodes the stack's kubernetes.extensions.<name> block into it
	// strictly.
	stack.ExtensionDecoder
	// Name is the key the stack configures it under.
	Name() string
	// Contribute returns the extension's objects for spec, given its decoded
	// settings. It runs only when the stack configures it. Checks that need
	// the cluster's capabilities belong here, before anything is applied.
	Contribute(spec *stack.Spec, settings any) ([]Contribution, error)
}

// Contribution is some objects an extension adds.
type Contribution struct {
	// Name names the contribution's own unit. Ignored when Service is set.
	Name string
	// Service joins the objects to that service's unit, after its own.
	Service string
	// Scope is where the objects go. The host scope needs a layered cluster.
	Scope identity.Scope
	// Readiness is the unit's rule, for a unit of its own. Empty means
	// [ReadyExists].
	Readiness Readiness
	// Objects are added with the identity's labels; the extension's copies
	// are not changed.
	Objects []*unstructured.Unstructured
	// Level is the unit's dependency level, for a unit of its own.
	Level int
}

// Inputs are what Render needs besides the spec.
type Inputs struct {
	// Secrets is the environment's secret plan. Required when the stack uses
	// any secret.
	Secrets *secret.Set
	// Images gives the reference to run for each service that is built, by
	// service name. A service with only an image runs that image.
	Images map[string]string
	// Loaded are image references the caller loaded onto the cluster's
	// nodes rather than pushing them to a registry. A container running one
	// never pulls it, so a missing image fails at once instead of pulling
	// something else published under the same name. Every other image not
	// in Repushed is pulled when the node does not have it.
	Loaded []string
	// Repushed are image references whose tag is pushed again with new
	// content, so a node must pull them every time a container starts.
	Repushed []string
	// PodAnnotations are annotations the caller adds to a service's pod
	// template, by service name. Unlike a stack file's, they may use the
	// identity's own domain: the caller owns it, so it can record facts of
	// its own there, such as which credentials a pod was started with. A key
	// k8s-rigging writes itself is refused.
	PodAnnotations map[string]map[string]string
	// ClusterID is stamped into the plan, so it is never applied to another
	// cluster.
	ClusterID string
	// Extensions contribute objects; each runs when the stack configures it.
	Extensions []Extension
}

// Render makes the plan for spec. Every problem is returned at once as a
// *spec.ValidationError, from github.com/blairham/stack-spec/stack.
func Render(s *stack.Spec, in Inputs) (*Plan, error) {
	if s == nil || s.Stack == nil || s.Stack.Model == nil {
		return nil, ErrNilSpec
	}
	r := &renderer{spec: s, in: in, id: s.Identity}
	if s.Isolation == stack.IsolationDedicated && !s.Capabilities.Layered {
		r.errorf("kubernetes.isolation", "the stack asks for a dedicated control plane, and the cluster is not layered")
	}
	units := map[string]*Unit{}
	for _, name := range slices.Sorted(maps.Keys(s.Services)) {
		if u := r.service(s.Services[name]); u != nil {
			units[name] = u
		}
	}
	host := r.extensions(units)
	if len(r.problems) > 0 {
		return nil, &spec.ValidationError{Problems: r.problems}
	}
	p := &Plan{
		identity: s.Identity, env: s.Env, clusterID: in.ClusterID, namespace: s.Namespace,
		layered: s.Capabilities.Layered, images: r.images(), more: s.Namespaces()[1:],
	}
	for _, u := range units {
		p.workload = append(p.workload, *u)
	}
	p.workload = append(p.workload, r.extra...)
	p.host = host
	sortUnits(p.workload)
	sortUnits(p.host)
	return p, nil
}

func sortUnits(us []Unit) {
	slices.SortFunc(us, func(a, b Unit) int { return cmp.Or(cmp.Compare(a.level, b.level), cmp.Compare(a.name, b.name)) })
}

type renderer struct {
	spec     *stack.Spec
	id       identity.Identity
	problems []spec.Problem
	extra    []Unit // extension units of their own, workload scope
	in       Inputs
}

func (r *renderer) errorf(path, format string, args ...any) {
	r.problems = append(r.problems, spec.Problem{Path: path, Message: fmt.Sprintf(format, args...)})
}

// images lists every image the services run, sorted and unique.
func (r *renderer) images() []string {
	var out []string
	for _, svc := range r.spec.Services {
		if ref := r.image(svc); ref != "" {
			out = append(out, ref)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// image is the reference a service runs: the built one when it is built.
func (r *renderer) image(svc stack.ResolvedService) string {
	if svc.Model.Build != nil {
		return r.in.Images[svc.Name]
	}
	return svc.Model.Image
}

// extensions runs every configured extension and places its contributions.
// It returns the host scope's units.
func (r *renderer) extensions(units map[string]*Unit) []Unit {
	var host []Unit
	byName := map[string]Extension{}
	for _, e := range r.in.Extensions {
		byName[e.Name()] = e
	}
	for _, name := range slices.Sorted(maps.Keys(r.spec.Stack.Extensions)) {
		p := "kubernetes.extensions." + name
		ext, ok := byName[name]
		if !ok {
			r.errorf(p, "the stack configures extension %q, and none is registered under that name", name)
			continue
		}
		cs, err := ext.Contribute(r.spec, r.spec.Stack.Extensions[name])
		if err != nil {
			r.errorf(p, "%v", err)
			continue
		}
		for i, c := range cs {
			cp := fmt.Sprintf("%s[%d]", p, i)
			objs := r.contributed(cp, c)
			switch {
			case objs == nil:
			case c.Scope == identity.ScopeHost:
				host = append(host, Unit{
					name: name + "/" + c.Name, level: c.Level, readiness: cmp.Or(c.Readiness, ReadyExists),
					timeout: defaultTimeout, objects: objs,
				})
			case c.Service != "":
				units[c.Service].objects = append(units[c.Service].objects, objs...)
			default:
				r.extra = append(r.extra, Unit{
					name: name + "/" + c.Name, level: c.Level, readiness: cmp.Or(c.Readiness, ReadyExists),
					timeout: defaultTimeout, objects: objs,
				})
			}
		}
	}
	return host
}

// contributed checks a contribution and returns labeled copies of its
// objects, or nil after recording what is wrong.
func (r *renderer) contributed(p string, c Contribution) []*unstructured.Unstructured {
	ok := r.placement(p, c)
	out := make([]*unstructured.Unstructured, 0, len(c.Objects))
	for j, o := range c.Objects {
		if o == nil || o.GetAPIVersion() == "" || o.GetKind() == "" || o.GetName() == "" {
			r.errorf(fmt.Sprintf("%s.objects[%d]", p, j), "an object needs an apiVersion, a kind and a name")
			ok = false
			continue
		}
		cp := o.DeepCopy()
		labels := cp.GetLabels()
		if labels == nil {
			labels = map[string]string{}
		}
		maps.Copy(labels, r.id.Labels(r.spec.Env))
		cp.SetLabels(labels)
		out = append(out, cp)
	}
	if !ok || len(out) == 0 {
		return nil
	}
	return out
}

// placement checks where a contribution goes, recording each problem.
func (r *renderer) placement(p string, c Contribution) bool {
	before := len(r.problems)
	switch c.Scope {
	case identity.ScopeWorkload:
	case identity.ScopeHost:
		if !r.spec.Capabilities.Layered {
			r.errorf(p, "a host-scope contribution needs a layered cluster")
		}
		if c.Service != "" {
			r.errorf(p, "a host-scope contribution forms a unit of its own; it cannot join service %q", c.Service)
		}
	default:
		r.errorf(p, "unknown scope %q", c.Scope)
	}
	if c.Service != "" {
		if _, exists := r.spec.Services[c.Service]; !exists {
			r.errorf(p, "no service %q to join", c.Service)
		}
	} else if c.Name == "" || strings.Contains(c.Name, "/") {
		r.errorf(p, "a contribution of its own needs a name without '/'")
	}
	return len(r.problems) == before
}

// toUnstructured converts a typed object, dropping the empty status and
// creation timestamps the converter adds, so the stable form holds only
// what was set.
func toUnstructured(obj runtime.Object) (*unstructured.Unstructured, error) {
	m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(obj)
	if err != nil {
		return nil, err
	}
	delete(m, "status")
	prune(m)
	return &unstructured.Unstructured{Object: m}, nil
}

func prune(v any) {
	switch t := v.(type) {
	case map[string]any:
		for k, child := range t {
			if k == "creationTimestamp" && child == nil {
				delete(t, k)
				continue
			}
			prune(child)
		}
	case []any:
		for _, child := range t {
			prune(child)
		}
	}
}

// Error is a constant error, so sentinel errors are immutable values.
type Error string

// Error returns the message.
func (e Error) Error() string { return string(e) }

// ErrNilSpec means Render was given no spec.
const ErrNilSpec Error = "render: nil spec"
