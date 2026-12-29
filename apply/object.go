// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package apply

import (
	"context"
	"encoding/json"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"

	"github.com/blairham/k8s-rigging/identity"
)

// applyObject applies o with server-side apply, after checking that what
// exists is this environment's. A rerunnable unit's object whose content
// changed is deleted and created again, since a Job cannot change in place.
// It returns the object as the server applied it, with its resourceVersion,
// which the readiness wait watches from instead of reading it again.
func (s *scopeRun) applyObject(
	ctx context.Context,
	u unit,
	o *unstructured.Unstructured,
) (*unstructured.Unstructured, error) {
	gvk := o.GroupVersionKind()
	ref := refOf(o)
	ri, _, err := s.resource(gvk.GroupKind(), gvk.Version, o.GetNamespace())
	if err != nil {
		return nil, wrap("finding the API of", ref, err)
	}
	live, err := ri.Get(ctx, o.GetName(), metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		live = nil
	case err != nil:
		return nil, wrap("reading", ref, err)
	case !s.owns(live.GetLabels()) && !s.opts.Adopt:
		return nil, &ForeignError{Object: ref}
	}
	recreated := false
	if u.rerunnable {
		if recreated, err = s.rerun(ctx, ri, o, live, u.timeout); err != nil {
			return nil, err
		}
	}
	data, err := json.Marshal(o.Object)
	if err != nil {
		return nil, err
	}
	force := true
	applied, err := ri.Patch(ctx, o.GetName(), types.ApplyPatchType, data,
		metav1.PatchOptions{FieldManager: s.id.FieldManager(), Force: &force})
	if err != nil {
		return nil, wrap("applying", ref, err)
	}
	s.res.Applied = append(s.res.Applied, ref)
	ev := EventApplied
	if recreated {
		ev = EventRecreated
	}
	s.emit(Event{Type: ev, Scope: s.scope, Unit: u.name, Object: ref})
	return applied, nil
}

// rerun stamps o with a hash of its content and, when the live object has
// another, deletes it and waits for it to go.
func (s *scopeRun) rerun(
	ctx context.Context,
	ri dynamic.ResourceInterface,
	o, live *unstructured.Unstructured,
	timeout time.Duration,
) (bool, error) {
	data, err := json.Marshal(o.Object)
	if err != nil {
		return false, err
	}
	sum := identity.Hash(data)
	ann := o.GetAnnotations()
	if ann == nil {
		ann = map[string]string{}
	}
	ann[s.id.ContentHashAnnotation()] = sum
	o.SetAnnotations(ann)
	if live == nil {
		return false, nil
	}
	if _, _, failed := jobReady(live); failed == nil && live.GetAnnotations()[s.id.ContentHashAnnotation()] == sum {
		return false, nil
	}
	if _, err := s.delete(ctx, ri, live); err != nil {
		return false, err
	}
	return true, s.gone(ctx, ri, live.GetName(), refOf(live), timeout)
}

// gone waits until name no longer exists.
func (s *scopeRun) gone(
	ctx context.Context,
	ri dynamic.ResourceInterface,
	name string,
	ref Ref,
	timeout time.Duration,
) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for first := true; ; first = false {
		_, err := ri.Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return wrap("waiting for the removal of", ref, err)
		}
		if first {
			s.emit(Event{Type: EventWaiting, Scope: s.scope, Object: ref, Message: "waiting for it to be deleted"})
		}
		if err := sleep(ctx, s.opts.Poll); err != nil {
			return wrap("waiting for the removal of", ref, err)
		}
	}
}

func namespaces(t *Target) dynamic.NamespaceableResourceInterface {
	return t.Dynamic.Resource(schema.GroupVersionResource{Version: "v1", Resource: "namespaces"})
}

// namespace makes sure the environment's namespace exists and is its own:
// a terminating one is waited out, one of another environment is a
// collision, and one without labels is refused unless adopting. Only a
// namespace this tool created is marked owned, so only that one is ever
// deleted.
func (a *run) namespace(ctx context.Context, t *Target, name string) error {
	s := a.scope(t, identity.ScopeWorkload, "")
	ref := Ref{Kind: kindNamespace, Name: name}
	ri := namespaces(t)
	live, err := ri.Get(ctx, name, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		return a.applyNamespace(ctx, ri, name, true)
	case err != nil:
		return wrap("reading", ref, err)
	case live.GetDeletionTimestamp() != nil:
		if err := s.gone(ctx, ri, name, ref, namespaceTimeout); err != nil {
			return err
		}
		return a.applyNamespace(ctx, ri, name, true)
	case a.owns(live.GetLabels()):
		return nil
	case live.GetLabels()[identity.ManagedByLabel] == a.id.Name:
		return &CollisionError{Namespace: name, Holder: live.GetLabels()[a.id.EnvironmentLabel()]}
	case !a.opts.Adopt:
		return &ForeignError{Object: ref}
	default:
		return a.applyNamespace(ctx, ri, name, false)
	}
}

func (a *run) applyNamespace(ctx context.Context, ri dynamic.ResourceInterface, name string, owned bool) error {
	md := map[string]any{"name": name, "labels": toAny(a.id.Labels(a.env))}
	if owned {
		md["annotations"] = map[string]any{a.id.OwnedNamespaceAnnotation(): "true"}
	}
	data, err := json.Marshal(map[string]any{"apiVersion": "v1", "kind": kindNamespace, "metadata": md})
	if err != nil {
		return err
	}
	force := true
	ref := Ref{Kind: kindNamespace, Name: name}
	if _, err := ri.Patch(ctx, name, types.ApplyPatchType, data,
		metav1.PatchOptions{FieldManager: a.id.FieldManager(), Force: &force}); err != nil {
		return wrap("applying", ref, err)
	}
	a.res.Applied = append(a.res.Applied, ref)
	a.emit(Event{Type: EventApplied, Scope: identity.ScopeWorkload, Object: ref})
	return nil
}
