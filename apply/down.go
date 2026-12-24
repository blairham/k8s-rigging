// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package apply

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

	"github.com/blairham/k8s-rigging/identity"
)

// DownOptions tune Down.
type DownOptions struct {
	// Protect reports namespaces the caller reserves: nothing in them is
	// deleted.
	Protect func(namespace string) bool
	// Events receives progress.
	Events func(Event)
	// Poll is how often deletion is checked; DefaultPoll when zero.
	Poll time.Duration
	// Wait returns only once the environment's namespace is gone.
	Wait bool
}

// Down removes an environment, without its stack: the members each
// ApplySet parent lists, then the parent, then the namespace if this tool
// created it. When a parent is missing or unusable, a sweep over every kind
// the cluster serves finds the environment's objects by their labels. An
// incomplete read is a [*ScanError], never "nothing there".
func Down(ctx context.Context, id identity.Identity, env identity.Env, t Targets, opts DownOptions) (*Result, error) {
	if t.Workload == nil {
		return nil, ErrNoTarget
	}
	if t.Host != nil && t.Host.ParentNamespace == "" {
		return nil, ErrNoParentNamespace
	}
	ns, err := id.Namespace(env)
	if err != nil {
		return nil, err
	}
	a := newRun(id, env, Options{Protect: opts.Protect, Events: opts.Events, Poll: opts.Poll})
	if err := a.protect(ns); err != nil {
		return nil, err
	}
	if t.Host != nil {
		if err := a.scope(t.Host, identity.ScopeHost, t.Host.ParentNamespace).down(ctx); err != nil {
			return a.res, err
		}
	}
	more, err := a.serviceNamespaces(ctx, t.Workload, ns)
	if err != nil {
		return a.res, err
	}
	if err := a.scope(t.Workload, identity.ScopeWorkload, ns).down(ctx); err != nil {
		return a.res, err
	}
	for _, n := range more {
		if err := a.dropNamespace(ctx, t.Workload, n, opts.Wait); err != nil {
			return a.res, err
		}
	}
	return a.res, a.dropNamespace(ctx, t.Workload, ns, opts.Wait)
}

// serviceNamespaces are the namespaces besides its own that carry the
// environment's labels: the ones its services lived in. Each is checked
// against Protect before anything is deleted.
func (a *run) serviceNamespaces(ctx context.Context, t *Target, own string) ([]string, error) {
	sel := metav1.ListOptions{LabelSelector: labels.SelectorFromSet(a.id.Labels(a.env)).String()}
	list, err := namespaces(t).List(ctx, sel)
	if err != nil {
		return nil, &ScanError{Err: err}
	}
	var out []string
	for _, n := range list.Items {
		if name := n.GetName(); name != own {
			if err := a.protect(name); err != nil {
				return nil, err
			}
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out, nil
}

// down deletes the scope's members and its parent.
func (s *scopeRun) down(ctx context.Context) error {
	m, found, err := s.readParent(ctx)
	var setErr *SetError
	switch {
	case errors.As(err, &setErr):
		// Not ours to delete; our objects are found by their labels.
		return s.sweep(ctx)
	case err != nil:
		return err
	case !found:
		return s.sweep(ctx)
	}
	if err := s.prune(ctx, m, nil); err != nil {
		return err
	}
	return s.dropParent(ctx)
}

func (s *scopeRun) dropParent(ctx context.Context) error {
	err := s.secrets().Delete(ctx, s.parentName, metav1.DeleteOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return wrap("deleting", s.parentRef(), err)
	}
	if err == nil {
		s.res.Deleted = append(s.res.Deleted, s.parentRef())
		s.emit(Event{Type: EventDeleted, Scope: s.scope, Object: s.parentRef()})
	}
	return nil
}

// sweep deletes every object, in any namespace, that carries the
// environment's labels, except namespaces, which dropNamespace decides on.
func (s *scopeRun) sweep(ctx context.Context) error {
	lists, err := s.t.Discovery.ServerPreferredResources()
	if err != nil {
		return &ScanError{Err: err}
	}
	sel := metav1.ListOptions{LabelSelector: labels.SelectorFromSet(s.id.Labels(s.env)).String()}
	for _, list := range lists {
		gv, err := schema.ParseGroupVersion(list.GroupVersion)
		if err != nil {
			return &ScanError{Err: err}
		}
		for _, r := range list.APIResources {
			if strings.Contains(r.Name, "/") || (r.Kind == kindNamespace && gv.Group == "") ||
				!slices.Contains(r.Verbs, "list") ||
				!slices.Contains(r.Verbs, "delete") {
				continue
			}
			ri := s.t.Dynamic.Resource(gv.WithResource(r.Name))
			in := func(ns string) dynamic.ResourceInterface {
				if ns == "" {
					return ri
				}
				return ri.Namespace(ns)
			}
			if err := s.pruneList(ctx, ri, in, gv.WithKind(r.Kind).GroupKind(), sel, nil); err != nil {
				return err
			}
		}
	}
	return nil
}

// dropNamespace deletes the namespace when this tool created it, and waits
// for it to go when asked.
func (a *run) dropNamespace(ctx context.Context, t *Target, name string, wait bool) error {
	ri := namespaces(t)
	ref := Ref{Kind: kindNamespace, Name: name}
	live, err := ri.Get(ctx, name, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		return nil
	case err != nil:
		return wrap("reading", ref, err)
	case !a.owns(live.GetLabels()) || live.GetAnnotations()[a.id.OwnedNamespaceAnnotation()] != "true":
		return nil
	}
	if live.GetDeletionTimestamp() == nil {
		uid := live.GetUID()
		err := ri.Delete(ctx, name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}})
		if err != nil && !apierrors.IsNotFound(err) {
			return wrap("deleting", ref, err)
		}
		a.res.Deleted = append(a.res.Deleted, ref)
		a.emit(Event{Type: EventDeleted, Scope: identity.ScopeWorkload, Object: ref})
	}
	if !wait {
		return nil
	}
	return a.scope(t, identity.ScopeWorkload, "").gone(ctx, ri, name, ref, namespaceTimeout)
}
