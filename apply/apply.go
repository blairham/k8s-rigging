// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package apply makes a [render.Plan] real, and takes it away again.
//
// Each scope (the environment's own cluster, and the host under a layered
// one) is one ApplySet, kubectl's KEP-3659 scheme, whose parent is a Secret
// that lists the kinds and namespaces its members may be in. Apply widens
// the parent to cover the old and new sets, applies with server-side apply,
// waits for each level to be ready, prunes what dropped out, and narrows the
// parent. A crash at any point leaves the parent listing a superset, so
// nothing leaks.
//
// It never touches what it did not create: an object without the identity's
// labels is refused unless the caller adopts it.
package apply

import (
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/discovery/cached/memory"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/restmapper"

	"github.com/blairham/k8s-rigging/identity"
	"github.com/blairham/k8s-rigging/render"
)

// DefaultPoll is how often a deletion is checked when Options leave it
// unset. Readiness is not polled: it is watched.
const DefaultPoll = time.Second

// kindNamespace and condTrue are spelled once.
const (
	kindNamespace = "Namespace"
	condTrue      = "True"
)

// namespaceTimeout bounds the wait for a terminating namespace to go.
const namespaceTimeout = 5 * time.Minute

// Target is one cluster to apply to.
type Target struct {
	Dynamic   dynamic.Interface
	Mapper    meta.ResettableRESTMapper
	Discovery discovery.DiscoveryInterface
	// ClusterID must equal the plan's, for the workload target.
	ClusterID string
	// ParentNamespace is where a host scope's ApplySet parent lives, and
	// where its objects go when they name no namespace. The workload scope's
	// parent lives in the environment's namespace.
	ParentNamespace string
}

// NewTarget makes a Target from a REST config.
func NewTarget(cfg *rest.Config, clusterID string) (*Target, error) {
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	disco, err := discovery.NewDiscoveryClientForConfig(cfg)
	if err != nil {
		return nil, err
	}
	return &Target{
		Dynamic: dyn, Discovery: disco, ClusterID: clusterID,
		Mapper: restmapper.NewDeferredDiscoveryRESTMapper(memory.NewMemCacheClient(disco)),
	}, nil
}

// Targets are the clusters of one environment.
type Targets struct {
	Workload *Target
	// Host is the cluster under a layered one. Without it, the host scope is
	// left alone.
	Host *Target
}

// Options tune Apply.
type Options struct {
	// Protect reports namespaces the caller reserves: nothing in them is
	// changed.
	Protect func(namespace string) bool
	// Events receives progress.
	Events func(Event)
	// Poll is how often a deletion that must finish before an object is
	// applied again is checked; DefaultPoll when zero. Readiness is watched,
	// not polled.
	Poll time.Duration
	// Adopt takes over objects that exist without the identity's labels,
	// instead of refusing them.
	Adopt bool
}

// Result lists what changed.
type Result struct {
	Applied []Ref
	Pruned  []Ref
	Deleted []Ref
}

// Ref names an object.
type Ref struct {
	Group, Kind, Namespace, Name string
}

func (r Ref) String() string {
	kind := schema.GroupKind{Group: r.Group, Kind: r.Kind}.String()
	if r.Namespace == "" {
		return kind + " " + r.Name
	}
	return kind + " " + r.Namespace + "/" + r.Name
}

func refOf(o *unstructured.Unstructured) Ref {
	gk := o.GroupVersionKind().GroupKind()
	return Ref{Group: gk.Group, Kind: gk.Kind, Namespace: o.GetNamespace(), Name: o.GetName()}
}

// EventType says what happened.
type EventType string

// The event types.
const (
	EventApplied   EventType = "applied"
	EventRecreated EventType = "recreated"
	EventPruned    EventType = "pruned"
	EventDeleted   EventType = "deleted"
	EventWaiting   EventType = "waiting"
	EventReady     EventType = "ready"
)

// Event is one step of progress.
type Event struct {
	Type    EventType
	Scope   identity.Scope
	Unit    string
	Message string
	Object  Ref
}

// unit is a render.Unit, or the secrets, as apply handles it.
type unit struct {
	name, service string
	readiness     render.Readiness
	objects       []*unstructured.Unstructured
	timeout       time.Duration
	level         int
	rerunnable    bool
}

func units(us []render.Unit) []unit {
	out := make([]unit, 0, len(us))
	for _, u := range us {
		out = append(out, unit{
			name: u.Name(), service: u.Service(), readiness: u.Readiness(), objects: u.Objects(),
			timeout: u.Timeout(), level: u.Level(), rerunnable: u.Rerunnable(),
		})
	}
	return out
}

// Apply makes plan real: secrets first, then each level of units in turn,
// each waited on before the next. On an error the ApplySet parent still
// lists everything that may exist, and nothing has been pruned.
func Apply(ctx context.Context, plan *render.Plan, secrets []*corev1.Secret, t Targets, opts Options) (*Result, error) {
	if plan == nil {
		return nil, ErrNilPlan
	}
	if t.Workload == nil {
		return nil, ErrNoTarget
	}
	if id := plan.ClusterID(); id != "" && id != t.Workload.ClusterID {
		return nil, &ClusterMismatchError{Plan: id, Cluster: t.Workload.ClusterID}
	}
	host := plan.Units(identity.ScopeHost)
	if len(host) > 0 && t.Host == nil {
		return nil, ErrNoHostTarget
	}
	if t.Host != nil && t.Host.ParentNamespace == "" {
		return nil, ErrNoParentNamespace
	}
	a := newRun(plan.Identity(), plan.Env(), opts)
	ns := plan.Namespace()
	for _, n := range plan.Namespaces() {
		if err := a.protect(n); err != nil {
			return nil, err
		}
	}
	first, err := secretUnit(secrets)
	if err != nil {
		return nil, err
	}
	for _, n := range plan.Namespaces() {
		if err := a.namespace(ctx, t.Workload, n); err != nil {
			return a.res, err
		}
	}
	work := append([]unit{first}, units(plan.Units(identity.ScopeWorkload))...)
	if err := a.scope(t.Workload, identity.ScopeWorkload, ns).apply(ctx, work); err != nil {
		return a.res, err
	}
	if t.Host != nil {
		if err := a.scope(t.Host, identity.ScopeHost, t.Host.ParentNamespace).apply(ctx, units(host)); err != nil {
			return a.res, err
		}
	}
	return a.res, nil
}

func secretUnit(secrets []*corev1.Secret) (unit, error) {
	u := unit{name: "secrets", readiness: render.ReadyExists, level: -1}
	for _, s := range secrets {
		m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(s)
		if err != nil {
			return u, err
		}
		o := &unstructured.Unstructured{Object: m}
		o.SetAPIVersion("v1")
		o.SetKind("Secret")
		u.objects = append(u.objects, o)
	}
	return u, nil
}

// run is one Apply or Down.
type run struct {
	res  *Result
	id   identity.Identity
	env  identity.Env
	opts Options
}

func newRun(id identity.Identity, env identity.Env, opts Options) *run {
	if opts.Poll <= 0 {
		opts.Poll = DefaultPoll
	}
	return &run{id: id, env: env, opts: opts, res: &Result{}}
}

func (a *run) emit(e Event) {
	if a.opts.Events != nil {
		a.opts.Events(e)
	}
}

func (a *run) protect(namespace string) error {
	if namespace != "" && a.opts.Protect != nil && a.opts.Protect(namespace) {
		return &ProtectedError{Namespace: namespace}
	}
	return nil
}

// owns reports whether an object carries every label of this environment.
func (a *run) owns(labels map[string]string) bool {
	for k, v := range a.id.Labels(a.env) {
		if labels[k] != v {
			return false
		}
	}
	return true
}

// sleep waits for d, or until ctx ends.
func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func wrap(what string, r Ref, err error) error {
	return fmt.Errorf("%s %s: %w", what, r, err)
}
