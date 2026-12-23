// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package inspect reads environments back from a cluster by their labels
// alone, without their stack: which exist, how healthy each is, and what
// each service is made of. It never changes anything.
package inspect

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

	"github.com/blairham/k8s-rigging/apply"
	"github.com/blairham/k8s-rigging/identity"
)

// Error is a constant error, so sentinel errors are immutable values.
type Error string

// Error returns the message.
func (e Error) Error() string { return string(e) }

// ErrNotFound means the environment does not exist.
const ErrNotFound Error = "inspect: environment not found"

// Health is an environment's overall state.
type Health string

// The health states.
const (
	// Healthy: every workload is ready and every Job complete.
	Healthy Health = "healthy"
	// Degraded: something is failing or not ready yet.
	Degraded Health = "degraded"
	// Paused: every long-running workload is scaled to zero.
	Paused Health = "paused"
	// Residue: the namespace is there and no workload is.
	Residue Health = "residue"
	// Terminating: the namespace is being deleted.
	Terminating Health = "terminating"
	// Unknown: it could not be read.
	Unknown Health = "unknown"
)

// State is one service's state.
type State string

// The service states.
const (
	StateReady    State = "ready"
	StatePending  State = "pending"
	StateRunning  State = "running"
	StateFailed   State = "failed"
	StateComplete State = "complete"
)

// Environment is one environment as the cluster shows it.
type Environment struct {
	Env       identity.Env
	Namespace string
	Health    Health
	Services  []Service
	// Foreign is set when the caller's Foreign hook claims it for another
	// tool.
	Foreign bool
}

// Service is one service as the cluster shows it.
type Service struct {
	// Selector selects its pods.
	Selector map[string]string
	Name     string
	// Controller is what runs it, such as "Deployment/web".
	Controller string
	State      State
	// Message says what it is waiting for, or why it failed.
	Message string
	// Objects are what exists for it, such as "Service/web", sorted.
	Objects  []string
	Ports    []Port
	Replicas int
	Ready    int
}

// Port is one port of a service's Service.
type Port struct {
	Name     string
	Protocol string
	Port     int
}

// Options tune List.
type Options struct {
	// Foreign reports environments another tool created, from their
	// namespace's labels.
	Foreign func(labels map[string]string) bool
}

// ScanError means some environments could not be read. Answered lists
// the namespaces that were.
type ScanError struct {
	Err      error
	Answered []string
}

func (e *ScanError) Error() string {
	return fmt.Sprintf("inspect: incomplete read (%d environments read): %v", len(e.Answered), e.Err)
}

// Unwrap returns the cause.
func (e *ScanError) Unwrap() error { return e.Err }

// kindJob is a Job's kind.
const kindJob = "Job"

func gvr(group, resource string) schema.GroupVersionResource {
	return schema.GroupVersionResource{Group: group, Version: "v1", Resource: resource}
}

// kinds are what a service is made of, controllers first.
func kinds() []struct {
	r          schema.GroupVersionResource
	kind       string
	controller bool
} {
	return []struct {
		r          schema.GroupVersionResource
		kind       string
		controller bool
	}{
		{gvr("apps", "deployments"), "Deployment", true},
		{gvr("apps", "statefulsets"), "StatefulSet", true},
		{gvr("batch", "jobs"), kindJob, true},
		{gvr("", "services"), "Service", false},
		{gvr("networking.k8s.io", "ingresses"), "Ingress", false},
		{gvr("", "persistentvolumeclaims"), "PersistentVolumeClaim", false},
	}
}

// List returns every environment of id in the cluster, sorted by
// namespace. When some cannot be read they are listed with Unknown health
// and a [*ScanError] is returned with the list.
func List(ctx context.Context, dyn dynamic.Interface, id identity.Identity, opts Options) ([]Environment, error) {
	sel := labels.SelectorFromSet(labels.Set{identity.ManagedByLabel: id.Name}).String()
	list, err := dyn.Resource(gvr("", "namespaces")).List(ctx, metav1.ListOptions{LabelSelector: sel})
	if err != nil {
		return nil, &ScanError{Err: err}
	}
	out := make([]Environment, 0, len(list.Items))
	var errs []error
	var answered []string
	for i := range list.Items {
		ns := &list.Items[i]
		env := identity.Env{Name: ns.GetLabels()[id.EnvironmentLabel()], Owner: ns.GetLabels()[id.OwnerLabel()]}
		e, derr := describe(ctx, dyn, id, env, ns)
		if derr != nil {
			errs = append(errs, derr)
			e = &Environment{Env: env, Namespace: ns.GetName(), Health: Unknown}
		} else {
			answered = append(answered, ns.GetName())
		}
		e.Foreign = opts.Foreign != nil && opts.Foreign(ns.GetLabels())
		out = append(out, *e)
	}
	slices.SortFunc(out, func(a, b Environment) int { return cmp.Compare(a.Namespace, b.Namespace) })
	if len(errs) > 0 {
		return out, &ScanError{Err: errors.Join(errs...), Answered: answered}
	}
	return out, nil
}

// Describe returns one environment, or [ErrNotFound].
func Describe(
	ctx context.Context,
	dyn dynamic.Interface,
	id identity.Identity,
	env identity.Env,
) (*Environment, error) {
	name, err := id.Namespace(env)
	if err != nil {
		return nil, err
	}
	ns, err := dyn.Resource(gvr("", "namespaces")).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return describe(ctx, dyn, id, env, ns)
}

func describe(
	ctx context.Context,
	dyn dynamic.Interface,
	id identity.Identity,
	env identity.Env,
	ns *unstructured.Unstructured,
) (*Environment, error) {
	e := &Environment{Env: env, Namespace: ns.GetName()}
	byName := map[string]*Service{}
	sel := metav1.ListOptions{LabelSelector: labels.SelectorFromSet(id.Labels(env)).String()}
	for _, k := range kinds() {
		list, err := dyn.Resource(k.r).Namespace(ns.GetName()).List(ctx, sel)
		if err != nil {
			return nil, fmt.Errorf("inspect: listing %s in %s: %w", k.r.Resource, ns.GetName(), err)
		}
		for i := range list.Items {
			o := &list.Items[i]
			name := o.GetLabels()[id.ServiceLabel()]
			if name == "" {
				continue
			}
			svc := byName[name]
			if svc == nil {
				svc = &Service{Name: name, Selector: id.SelectorLabels(name)}
				byName[name] = svc
			}
			svc.Objects = append(svc.Objects, k.kind+"/"+o.GetName())
			switch {
			case k.controller && svc.Controller == "":
				svc.Controller = k.kind + "/" + o.GetName()
				controllerState(svc, o)
			case k.kind == "Service":
				svc.Ports = append(svc.Ports, ports(o)...)
			}
		}
	}
	for _, s := range byName {
		slices.Sort(s.Objects)
		e.Services = append(e.Services, *s)
	}
	slices.SortFunc(e.Services, func(a, b Service) int { return cmp.Compare(a.Name, b.Name) })
	e.Health = health(ns, e.Services)
	return e, nil
}

func controllerState(svc *Service, o *unstructured.Unstructured) {
	ready, waiting, failed := apply.Ready(o)
	isJob := o.GetKind() == kindJob
	svc.Replicas, svc.Ready = replicas(o)
	switch {
	case failed != nil:
		svc.State, svc.Message = StateFailed, failed.Error()
	case ready && isJob:
		svc.State = StateComplete
	case ready:
		svc.State = StateReady
	case svc.Ready > 0 || isJob:
		svc.State, svc.Message = StateRunning, waiting
	default:
		svc.State, svc.Message = StatePending, waiting
	}
}

func replicas(o *unstructured.Unstructured) (want, ready int) {
	if o.GetKind() == kindJob {
		done, _, _ := unstructured.NestedInt64(o.Object, "status", "succeeded") //nolint:errcheck // absent is zero
		return 1, int(min(done, 1))
	}
	n, found, err := unstructured.NestedInt64(o.Object, "spec", "replicas")
	if !found || err != nil {
		n = 1
	}
	r, _, _ := unstructured.NestedInt64(o.Object, "status", "readyReplicas") //nolint:errcheck // absent is zero
	return int(n), int(r)
}

func ports(o *unstructured.Unstructured) []Port {
	list, _, _ := unstructured.NestedSlice(o.Object, "spec", "ports") //nolint:errcheck // absent is none
	out := make([]Port, 0, len(list))
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		p := Port{}
		p.Name, _ = m["name"].(string)         //nolint:errcheck // absent is empty
		p.Protocol, _ = m["protocol"].(string) //nolint:errcheck // absent is empty
		if n, ok := m["port"].(int64); ok {
			p.Port = int(n)
		}
		out = append(out, p)
	}
	return out
}

func health(ns *unstructured.Unstructured, services []Service) Health {
	if ns.GetDeletionTimestamp() != nil {
		return Terminating
	}
	running, paused, bad := 0, 0, false
	for _, s := range services {
		if s.Controller == "" {
			continue
		}
		running++
		if s.State != StateComplete && s.Replicas == 0 {
			paused++
			continue
		}
		bad = bad || (s.State != StateReady && s.State != StateComplete)
	}
	switch {
	case running == 0:
		return Residue
	case paused > 0 && paused == running:
		return Paused
	case bad:
		return Degraded
	}
	return Healthy
}
