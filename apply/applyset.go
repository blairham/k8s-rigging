// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package apply

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"

	"github.com/blairham/k8s-rigging/identity"
)

// The ApplySet parent's annotations, from KEP-3659.
const (
	containsGroupKindsAnnotation   = "applyset.kubernetes.io/contains-group-kinds"
	additionalNamespacesAnnotation = "applyset.kubernetes.io/additional-namespaces"
)

// members is what an ApplySet covers: the group-kinds its members are of,
// and the namespaces they are in besides the parent's.
type members struct {
	kinds      []string // schema.GroupKind.String(), sorted
	namespaces []string // sorted, without the parent's
}

func (m members) union(o members) members {
	return members{
		kinds:      sortedUnion(m.kinds, o.kinds),
		namespaces: sortedUnion(m.namespaces, o.namespaces),
	}
}

func sortedUnion(a, b []string) []string {
	out := slices.Concat(a, b)
	slices.Sort(out)
	return slices.Compact(out)
}

func splitList(s string) []string {
	if s == "" {
		return nil
	}
	out := strings.Split(s, ",")
	slices.Sort(out)
	return slices.Compact(out)
}

// key identifies a desired object.
type key struct {
	gk              schema.GroupKind
	namespace, name string
}

// scopeRun applies or removes one scope's ApplySet.
type scopeRun struct {
	*run
	t          *Target
	scope      identity.Scope
	parentNS   string
	parentName string
	setID      string
}

func (a *run) scope(t *Target, scope identity.Scope, parentNS string) *scopeRun {
	name := a.id.ApplySetParentName(scope)
	return &scopeRun{
		run: a, t: t, scope: scope, parentNS: parentNS, parentName: name,
		setID: a.id.ApplySetID(name, parentNS),
	}
}

func (s *scopeRun) parentRef() Ref {
	return Ref{Kind: "Secret", Namespace: s.parentNS, Name: s.parentName}
}

func (s *scopeRun) secrets() dynamic.ResourceInterface {
	return s.t.Dynamic.Resource(schema.GroupVersionResource{Version: "v1", Resource: "secrets"}).Namespace(s.parentNS)
}

// readParent returns what the parent lists, and false when there is none.
func (s *scopeRun) readParent(ctx context.Context) (members, bool, error) {
	p, err := s.secrets().Get(ctx, s.parentName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return members{}, false, nil
	}
	if err != nil {
		return members{}, false, wrap("reading", s.parentRef(), err)
	}
	if id := p.GetLabels()[identity.ApplySetIDLabel]; id != s.setID {
		return members{}, false, &SetError{
			Parent: s.parentRef(),
			Reason: "its ApplySet ID is " + quote(id) + ", not " + s.setID,
		}
	}
	if tool := p.GetAnnotations()[identity.ApplySetToolingAnnotation]; tool != s.id.ApplySetTooling() {
		return members{}, false, &SetError{Parent: s.parentRef(), Reason: "it is managed by " + quote(tool)}
	}
	ann := p.GetAnnotations()
	m := members{
		kinds:      splitList(ann[containsGroupKindsAnnotation]),
		namespaces: splitList(ann[additionalNamespacesAnnotation]),
	}
	for _, k := range m.kinds {
		if gk := schema.ParseGroupKind(k); gk.Kind == "" {
			return members{}, false, &SetError{Parent: s.parentRef(), Reason: "it lists an unreadable kind " + quote(k)}
		}
	}
	return m, true, nil
}

func quote(s string) string { return `"` + s + `"` }

// writeParent records m on the parent, creating it when absent.
func (s *scopeRun) writeParent(ctx context.Context, m members) error {
	labels := s.id.Labels(s.env)
	labels[identity.ApplySetIDLabel] = s.setID
	p := map[string]any{
		"apiVersion": "v1", "kind": "Secret", "type": "Opaque",
		"metadata": map[string]any{
			"name": s.parentName, "namespace": s.parentNS, "labels": toAny(labels),
			"annotations": map[string]any{
				identity.ApplySetToolingAnnotation: s.id.ApplySetTooling(),
				containsGroupKindsAnnotation:       strings.Join(m.kinds, ","),
				additionalNamespacesAnnotation:     strings.Join(m.namespaces, ","),
			},
		},
	}
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	force := true
	_, err = s.secrets().Patch(ctx, s.parentName, types.ApplyPatchType, data,
		metav1.PatchOptions{FieldManager: s.id.FieldManager(), Force: &force})
	if err != nil {
		return wrap("recording ApplySet parent", s.parentRef(), err)
	}
	return nil
}

func toAny(m map[string]string) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// resource returns the client for objects of gvk in namespace, resetting
// the mapper once when the kind is new to it, as after a CRD is created.
func (s *scopeRun) resource(gk schema.GroupKind, version, namespace string) (dynamic.ResourceInterface, bool, error) {
	var versions []string
	if version != "" {
		versions = []string{version}
	}
	m, err := s.t.Mapper.RESTMapping(gk, versions...)
	if meta.IsNoMatchError(err) {
		s.t.Mapper.Reset()
		m, err = s.t.Mapper.RESTMapping(gk, versions...)
	}
	if err != nil {
		return nil, false, err
	}
	if m.Scope.Name() == meta.RESTScopeNameNamespace {
		return s.t.Dynamic.Resource(m.Resource).Namespace(namespace), true, nil
	}
	return s.t.Dynamic.Resource(m.Resource), false, nil
}

// prune deletes members of the set that are listed in m and not wanted.
func (s *scopeRun) prune(ctx context.Context, m members, want map[key]bool) error {
	namespaces := sortedUnion([]string{s.parentNS}, m.namespaces)
	sel := metav1.ListOptions{LabelSelector: identity.ApplySetPartOfLabel + "=" + s.setID}
	for _, k := range m.kinds {
		gk := schema.ParseGroupKind(k)
		for _, ns := range namespaces {
			ri, namespaced, err := s.resource(gk, "", ns)
			if meta.IsNoMatchError(err) {
				break // the kind is gone, and its objects with it
			}
			if err != nil {
				return err
			}
			if err := s.pruneList(ctx, ri, func(string) dynamic.ResourceInterface { return ri }, gk, sel, want); err != nil {
				return err
			}
			if !namespaced {
				break
			}
		}
	}
	return nil
}

// pruneList deletes the objects list returns that are not wanted. in gives
// the client for an object's namespace.
func (s *scopeRun) pruneList(
	ctx context.Context,
	ri dynamic.ResourceInterface,
	in func(namespace string) dynamic.ResourceInterface,
	gk schema.GroupKind,
	sel metav1.ListOptions,
	want map[key]bool,
) error {
	list, err := ri.List(ctx, sel)
	if err != nil {
		return &ScanError{Err: err}
	}
	for i := range list.Items {
		o := &list.Items[i]
		if want[key{gk: gk, namespace: o.GetNamespace(), name: o.GetName()}] {
			continue
		}
		deleted, err := s.delete(ctx, in(o.GetNamespace()), o)
		if err != nil {
			return err
		}
		if !deleted {
			continue
		}
		s.res.Pruned = append(s.res.Pruned, refOf(o))
		s.emit(Event{Type: EventPruned, Scope: s.scope, Object: refOf(o)})
	}
	return nil
}

// delete removes o, if it is still the object that was read, and reports
// whether this call removed it.
func (s *scopeRun) delete(
	ctx context.Context,
	ri dynamic.ResourceInterface,
	o *unstructured.Unstructured,
) (bool, error) {
	uid := o.GetUID()
	bg := metav1.DeletePropagationBackground
	err := ri.Delete(ctx, o.GetName(), metav1.DeleteOptions{
		PropagationPolicy: &bg, Preconditions: &metav1.Preconditions{UID: &uid},
	})
	switch {
	case err == nil:
		return true, nil
	case apierrors.IsNotFound(err), apierrors.IsConflict(err):
		return false, nil // gone already, or replaced by another object
	default:
		return false, wrap("deleting", refOf(o), err)
	}
}

// desired labels each object as a member, gives a namespace to those that
// need one, and returns the set and what it covers.
func (s *scopeRun) desired(us []unit) (map[key]bool, members, error) {
	want := map[key]bool{}
	kinds, namespaces := map[string]bool{}, map[string]bool{}
	for _, u := range us {
		for _, o := range u.objects {
			if err := s.member(o); err != nil {
				return nil, members{}, err
			}
			gvk := o.GroupVersionKind()
			want[key{gk: gvk.GroupKind(), namespace: o.GetNamespace(), name: o.GetName()}] = true
			kinds[gvk.GroupKind().String()] = true
			if ns := o.GetNamespace(); ns != "" && ns != s.parentNS {
				namespaces[ns] = true
			}
		}
	}
	return want, members{kinds: slices.Sorted(maps.Keys(kinds)), namespaces: slices.Sorted(maps.Keys(namespaces))}, nil
}

// member gives o a namespace when it needs one and is given none, checks
// that namespace is not protected, and labels o as a member of the set.
func (s *scopeRun) member(o *unstructured.Unstructured) error {
	if o.GetNamespace() == "" {
		gvk := o.GroupVersionKind()
		_, namespaced, err := s.resource(gvk.GroupKind(), gvk.Version, "")
		if err != nil && !meta.IsNoMatchError(err) {
			return err
		}
		if namespaced || err != nil {
			o.SetNamespace(s.parentNS)
		}
	}
	if err := s.protect(o.GetNamespace()); err != nil {
		return err
	}
	labels := o.GetLabels()
	if labels == nil {
		labels = map[string]string{}
	}
	maps.Copy(labels, s.id.Labels(s.env))
	labels[identity.ApplySetPartOfLabel] = s.setID
	o.SetLabels(labels)
	return nil
}

// apply runs the scope: widen, apply level by level, prune, narrow.
func (s *scopeRun) apply(ctx context.Context, us []unit) error {
	if err := s.protect(s.parentNS); err != nil {
		return err
	}
	want, next, err := s.desired(us)
	if err != nil {
		return err
	}
	old, _, err := s.readParent(ctx)
	if err != nil {
		return err
	}
	wide := old.union(next)
	if err := s.writeParent(ctx, wide); err != nil {
		return err
	}
	if err := s.levels(ctx, us); err != nil {
		return err
	}
	if err := s.prune(ctx, wide, want); err != nil {
		return err
	}
	return s.writeParent(ctx, next)
}

// levels applies each level's units, then waits for all of them, from the
// objects as the server applied them.
func (s *scopeRun) levels(ctx context.Context, us []unit) error {
	for start := 0; start < len(us); {
		end := start + 1
		for end < len(us) && us[end].level == us[start].level {
			end++
		}
		level := us[start:end]
		begun := time.Now()
		applied := make([][]*unstructured.Unstructured, len(level))
		for i, u := range level {
			for _, o := range u.objects {
				live, err := s.applyObject(ctx, u, o)
				if err != nil {
					return err
				}
				applied[i] = append(applied[i], live)
			}
		}
		var errs []error
		for i, u := range level {
			if err := s.wait(ctx, u, applied[i], begun.Add(u.timeout)); err != nil {
				errs = append(errs, err)
			}
		}
		if err := errors.Join(errs...); err != nil {
			return err
		}
		start = end
	}
	return nil
}
