// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package apply_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

	"github.com/blairham/k8s-rigging/apply"
	"github.com/blairham/k8s-rigging/capability"
	"github.com/blairham/k8s-rigging/identity"
	"github.com/blairham/k8s-rigging/render"
	"github.com/blairham/k8s-rigging/stack"
)

const shopV1 = `apiVersion: v1alpha1
name: shop
kubernetes:
  secrets:
    db-password: {generate: {length: 16}}
services:
  db:
    image: example.dev/db:1
    ports: [{container: 5432, name: pg}]
    secrets: {PASSWORD: {ref: db-password}}
    kubernetes: {kind: StatefulSet}
  migrate:
    image: example.dev/migrate:1
    dependsOn: {db: {condition: started}}
    kubernetes: {kind: Job}
  web:
    image: example.dev/web:1
    ports: [{container: 3000}]
    dependsOn: {migrate: {condition: completed}}
`

// shopV2 drops db and changes the migration.
const shopV2 = `apiVersion: v1alpha1
name: shop
kubernetes:
  secrets:
    db-password: {generate: {length: 16}}
services:
  migrate:
    image: example.dev/migrate:2
    kubernetes: {kind: Job}
  web:
    image: example.dev/web:1
    ports: [{container: 3000}]
    dependsOn: {migrate: {condition: completed}}
`

const webOnly = `apiVersion: v1alpha1
name: shop
services:
  web:
    image: example.dev/web:1
    ports: [{container: 3000}]
`

const fast = 20 * time.Millisecond

func (c *cluster) parentKinds(ns string) string {
	c.t.Helper()
	p := c.get(secrets(), ns, "rigging-applyset")
	if p == nil {
		return "<no parent>"
	}
	return p.GetAnnotations()["applyset.kubernetes.io/contains-group-kinds"]
}

// TestApplyPruneRerun applies a stack, then a changed one: the dropped
// service is pruned, the changed Job runs again, and the parent narrows.
func TestApplyPruneRerun(t *testing.T) {
	c := envtest(t)
	env := identity.Env{Name: "prune"}
	p1, s1 := c.build(shopV1, env, capability.Capabilities{})
	ns := p1.Namespace()
	c.controller(ns, nil)

	ev := &events{}
	res, err := apply.Apply(
		t.Context(),
		p1,
		s1,
		apply.Targets{Workload: c.target},
		apply.Options{Poll: fast, Events: ev.add},
	)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := c.parentKinds(ns), "Deployment.apps,Job.batch,Secret,Service,StatefulSet.apps"; got != want {
		t.Errorf("parent kinds = %q, want %q", got, want)
	}
	db := c.get(statefulSets(), ns, "db")
	if db == nil || db.GetLabels()[identity.ApplySetPartOfLabel] == "" ||
		db.GetLabels()[identity.ManagedByLabel] != "rigging" {
		t.Fatalf("db = %v", db)
	}
	if ns := c.get(gvr("", "namespaces"), "", ns); ns.GetAnnotations()["rigging.io/owned"] != "true" {
		t.Errorf("a created namespace is not marked owned: %v", ns.GetAnnotations())
	}
	if !slices.Contains(refs(res.Applied), "Secret "+ns+"/db-password") {
		t.Errorf("applied = %v", refs(res.Applied))
	}
	// Levels: db is ready before migrate is applied, migrate before web.
	order := []string{}
	for _, e := range ev.list {
		if e.Type == apply.EventReady {
			order = append(order, e.Unit)
		}
	}
	if !slices.Equal(order, []string{"db", "migrate", "web"}) {
		t.Errorf("ready order = %v", order)
	}

	p2, s2 := c.build(shopV2, env, capability.Capabilities{})
	ev = &events{}
	res, err = apply.Apply(
		t.Context(),
		p2,
		s2,
		apply.Targets{Workload: c.target},
		apply.Options{Poll: fast, Events: ev.add},
	)
	if err != nil {
		t.Fatal(err)
	}
	if !ev.has(apply.EventRecreated, "Job", "migrate") {
		t.Error("the changed Job was not run again")
	}
	if got := refs(res.Pruned); !slices.Equal(got, []string{"Service " + ns + "/db", "StatefulSet.apps " + ns + "/db"}) {
		t.Errorf("pruned = %v", got)
	}
	if c.get(statefulSets(), ns, "db") != nil {
		t.Error("db still exists")
	}
	if got, want := c.parentKinds(ns), "Deployment.apps,Job.batch,Secret,Service"; got != want {
		t.Errorf("parent kinds after narrowing = %q, want %q", got, want)
	}

	// Again, unchanged: nothing reruns and nothing is pruned.
	ev = &events{}
	res, err = apply.Apply(
		t.Context(),
		p2,
		s2,
		apply.Targets{Workload: c.target},
		apply.Options{Poll: fast, Events: ev.add},
	)
	if err != nil {
		t.Fatal(err)
	}
	if ev.has(apply.EventRecreated, "Job", "migrate") || len(res.Pruned) > 0 {
		t.Errorf("an unchanged apply recreated or pruned: %v", refs(res.Pruned))
	}
}

// TestFailedLevelKeepsSuperset: when a level fails, nothing is pruned and
// the parent still lists the old kinds. The pods' problems are reported.
// Once fixed, the next apply finishes the job.
func TestFailedLevelKeepsSuperset(t *testing.T) {
	c := envtest(t)
	env := identity.Env{Name: "superset"}
	p1, s1 := c.build(shopV1, env, capability.Capabilities{})
	ns := p1.Namespace()
	var failing atomic.Bool
	c.controller(ns, func(string) bool { return failing.Load() })
	opts := apply.Options{Poll: fast}
	if _, err := apply.Apply(t.Context(), p1, s1, apply.Targets{Workload: c.target}, opts); err != nil {
		t.Fatal(err)
	}

	c.pod(ns, "migrate-abc", "migrate", "ImagePullBackOff")
	failing.Store(true)
	p2, s2 := c.build(shopV2, env, capability.Capabilities{})
	_, err := apply.Apply(t.Context(), p2, s2, apply.Targets{Workload: c.target}, opts)
	nr := asA[*apply.NotReadyError](t, err)
	if nr.Unit != "migrate" || nr.Cause == nil || !strings.Contains(nr.Cause.Error(), "BackoffLimitExceeded") {
		t.Errorf("not ready = %v", nr)
	}
	if len(nr.Pods) != 1 || nr.Pods[0].Reason != "ImagePullBackOff" || nr.Pods[0].Pod != "migrate-abc" {
		t.Errorf("pod problems = %v", nr.Pods)
	}
	if c.get(statefulSets(), ns, "db") == nil {
		t.Error("db was pruned after a failed level")
	}
	if got := c.parentKinds(ns); !strings.Contains(got, "StatefulSet.apps") {
		t.Errorf("parent kinds after a failure = %q, want the superset", got)
	}

	failing.Store(false)
	if _, err := apply.Apply(t.Context(), p2, s2, apply.Targets{Workload: c.target}, opts); err != nil {
		t.Fatalf("a failed Job with unchanged content is run again: %v", err)
	}
	if c.get(statefulSets(), ns, "db") != nil || strings.Contains(c.parentKinds(ns), "StatefulSet") {
		t.Error("the finished apply did not prune and narrow")
	}
}

// pod makes a pod of service whose container waits for reason.
func (c *cluster) pod(ns, name, service, reason string) {
	c.t.Helper()
	p := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: map[string]string{"rigging.io/service": service}},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "main", Image: "example.dev/missing:1"}}},
	}
	created, err := c.cs.CoreV1().Pods(ns).Create(c.t.Context(), p, metav1.CreateOptions{})
	if err != nil {
		c.t.Fatal(err)
	}
	created.Status.ContainerStatuses = []corev1.ContainerStatus{{
		Name: "main", Image: "example.dev/missing:1",
		State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: reason, Message: "pull failed"}},
	}}
	if _, err := c.cs.CoreV1().Pods(ns).UpdateStatus(c.t.Context(), created, metav1.UpdateOptions{}); err != nil {
		c.t.Fatal(err)
	}
}

func TestForeignObjectsAndAdoption(t *testing.T) {
	c := envtest(t)
	p, s := c.build(webOnly, identity.Env{Name: "foreign"}, capability.Capabilities{})
	ns := p.Namespace()
	c.controller(ns, nil)
	opts := apply.Options{Poll: fast}
	if _, err := apply.Apply(t.Context(), p, s, apply.Targets{Workload: c.target}, opts); err != nil {
		t.Fatal(err)
	}
	if err := c.cs.CoreV1().Services(ns).Delete(t.Context(), "web", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	stranger := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: ns},
		Spec:       corev1.ServiceSpec{Ports: []corev1.ServicePort{{Port: 3000}}},
	}
	if _, err := c.cs.CoreV1().Services(ns).Create(t.Context(), stranger, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	_, err := apply.Apply(t.Context(), p, s, apply.Targets{Workload: c.target}, opts)
	if fe := asA[*apply.ForeignError](t, err); fe.Object.String() != "Service "+ns+"/web" {
		t.Errorf("foreign = %v", fe.Object)
	}
	if svc := c.get(services(), ns, "web"); len(svc.GetLabels()) != 0 {
		t.Errorf("a refused object was changed: %v", svc.GetLabels())
	}
	opts.Adopt = true
	if _, err := apply.Apply(t.Context(), p, s, apply.Targets{Workload: c.target}, opts); err != nil {
		t.Fatal(err)
	}
	if svc := c.get(services(), ns, "web"); svc.GetLabels()[identity.ManagedByLabel] != "rigging" {
		t.Errorf("an adopted object lacks the labels: %v", svc.GetLabels())
	}
}

// TestAdoptedNamespaceIsKept: a namespace that existed is refused, then
// adopted, and Down leaves it in place while removing what was applied.
func TestAdoptedNamespaceIsKept(t *testing.T) {
	c := envtest(t)
	env := identity.Env{Name: "adopted"}
	p, s := c.build(webOnly, env, capability.Capabilities{})
	ns := p.Namespace()
	if _, err := c.cs.CoreV1().
		Namespaces().
		Create(t.Context(), &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	c.controller(ns, nil)
	_, err := apply.Apply(t.Context(), p, s, apply.Targets{Workload: c.target}, apply.Options{Poll: fast})
	if fe := asA[*apply.ForeignError](t, err); fe.Object.Kind != "Namespace" {
		t.Errorf("foreign = %v", fe.Object)
	}
	if _, aerr := apply.Apply(
		t.Context(),
		p,
		s,
		apply.Targets{Workload: c.target},
		apply.Options{Poll: fast, Adopt: true},
	); aerr != nil {
		t.Fatal(aerr)
	}
	res, err := apply.Down(t.Context(), identity.Default(), env, apply.Targets{Workload: c.target}, apply.DownOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(refs(res.Deleted), "Namespace "+ns) {
		t.Error("Down deleted a namespace it did not create")
	}
	got := c.get(gvr("", "namespaces"), "", ns)
	if got == nil || got.GetDeletionTimestamp() != nil {
		t.Error("the adopted namespace is going")
	}
	if c.get(deployments(), ns, "web") != nil {
		t.Error("Down left the deployment")
	}
}

func TestNamespaceCollision(t *testing.T) {
	c := envtest(t)
	p, s := c.build(webOnly, identity.Env{Name: "clash"}, capability.Capabilities{})
	theirs := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: p.Namespace(), Labels: map[string]string{
		identity.ManagedByLabel: "rigging", "rigging.io/environment": "other",
	}}}
	if _, err := c.cs.CoreV1().Namespaces().Create(t.Context(), theirs, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	_, err := apply.Apply(t.Context(), p, s, apply.Targets{Workload: c.target}, apply.Options{Adopt: true})
	if ce := asA[*apply.CollisionError](t, err); ce.Holder != "other" {
		t.Errorf("collision = %v", ce)
	}
}

func TestDown(t *testing.T) {
	c := envtest(t)
	env := identity.Env{Name: "down", Owner: "alice"}
	p, s := c.build(shopV1, env, capability.Capabilities{})
	ns := p.Namespace()
	c.controller(ns, nil)
	if _, err := apply.Apply(t.Context(), p, s, apply.Targets{Workload: c.target}, apply.Options{Poll: fast}); err != nil {
		t.Fatal(err)
	}
	res, err := apply.Down(t.Context(), identity.Default(), env, apply.Targets{Workload: c.target}, apply.DownOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Namespace " + ns, "Secret " + ns + "/rigging-applyset", "StatefulSet.apps " + ns + "/db"} {
		if !slices.Contains(refs(res.Deleted), want) && !slices.Contains(refs(res.Pruned), want) {
			t.Errorf("%s was not deleted: deleted %v, pruned %v", want, refs(res.Deleted), refs(res.Pruned))
		}
	}
	if c.get(deployments(), ns, "web") != nil || c.get(jobs(), ns, "migrate") != nil {
		t.Error("members remain")
	}
	if got := c.get(gvr("", "namespaces"), "", ns); got == nil || got.GetDeletionTimestamp() == nil {
		t.Error("the namespace is not being deleted")
	}
}

// TestDownSweepsWithoutParent: with the parent gone, Down still finds the
// environment's objects by their labels.
func TestDownSweepsWithoutParent(t *testing.T) {
	c := envtest(t)
	env := identity.Env{Name: "sweep"}
	p, s := c.build(webOnly, env, capability.Capabilities{})
	ns := p.Namespace()
	c.controller(ns, nil)
	if _, err := apply.Apply(t.Context(), p, s, apply.Targets{Workload: c.target}, apply.Options{Poll: fast}); err != nil {
		t.Fatal(err)
	}
	if err := c.cs.CoreV1().Secrets(ns).Delete(t.Context(), "rigging-applyset", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	res, err := apply.Down(t.Context(), identity.Default(), env, apply.Targets{Workload: c.target}, apply.DownOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if c.get(deployments(), ns, "web") != nil || c.get(services(), ns, "web") != nil {
		t.Errorf(
			"the sweep missed members: pruned %v; deployment %v; service %v",
			refs(res.Pruned),
			c.get(deployments(), ns, "web"),
			c.get(services(), ns, "web"),
		)
	}
}

// TestTerminatingNamespaceIsWaitedOut: applying while the namespace is
// still going waits for it, then creates it again. The test finalizes the
// namespace when apply says it is waiting, as the namespace controller
// envtest lacks would.
func TestTerminatingNamespaceIsWaitedOut(t *testing.T) {
	c := envtest(t)
	env := identity.Env{Name: "again"}
	p, s := c.build(webOnly, env, capability.Capabilities{})
	ns := p.Namespace()
	c.controller(ns, nil)
	if _, err := apply.Apply(t.Context(), p, s, apply.Targets{Workload: c.target}, apply.Options{Poll: fast}); err != nil {
		t.Fatal(err)
	}
	if _, err := apply.Down(
		t.Context(),
		identity.Default(),
		env,
		apply.Targets{Workload: c.target},
		apply.DownOptions{},
	); err != nil {
		t.Fatal(err)
	}
	ev := &events{}
	finalized := false
	opts := apply.Options{Poll: fast, Events: func(e apply.Event) {
		ev.add(e)
		if e.Type == apply.EventWaiting && e.Object.Kind == "Namespace" && !finalized {
			finalized = true
			live, err := c.cs.CoreV1().Namespaces().Get(t.Context(), ns, metav1.GetOptions{})
			if err == nil {
				live.Spec.Finalizers = nil
				_, err = c.cs.CoreV1().Namespaces().Finalize(t.Context(), live, metav1.UpdateOptions{})
			}
			if err != nil {
				t.Error(err)
			}
		}
	}}
	if _, err := apply.Apply(t.Context(), p, s, apply.Targets{Workload: c.target}, opts); err != nil {
		t.Fatal(err)
	}
	if !finalized || !ev.has(apply.EventApplied, "Namespace", ns) {
		t.Error("apply did not wait for the terminating namespace and create it again")
	}
	if got := c.get(gvr("", "namespaces"), "", ns); got == nil || got.GetDeletionTimestamp() != nil {
		t.Error("the namespace is not back")
	}
}

func TestProtect(t *testing.T) {
	c := envtest(t)
	env := identity.Env{Name: "guarded"}
	p, s := c.build(webOnly, env, capability.Capabilities{})
	protect := func(ns string) bool { return ns == p.Namespace() }
	_, err := apply.Apply(t.Context(), p, s, apply.Targets{Workload: c.target}, apply.Options{Protect: protect})
	if pe := asA[*apply.ProtectedError](t, err); pe.Namespace != p.Namespace() {
		t.Errorf("protected = %v", pe)
	}
	if c.get(gvr("", "namespaces"), "", p.Namespace()) != nil {
		t.Error("a protected namespace was created")
	}
	_, err = apply.Down(
		t.Context(),
		identity.Default(),
		env,
		apply.Targets{Workload: c.target},
		apply.DownOptions{Protect: protect},
	)
	asA[*apply.ProtectedError](t, err)
}

// hostConfig contributes one ConfigMap per name to the host scope.
type hostConfig struct{}

type hostSettings struct {
	Names []string `yaml:"names"`
}

func (hostConfig) Name() string     { return "hostcfg" }
func (hostConfig) NewSettings() any { return &hostSettings{} }

func (hostConfig) Contribute(_ *stack.Spec, settings any) ([]render.Contribution, error) {
	set, ok := settings.(*hostSettings)
	if !ok {
		return nil, errors.New("bad settings")
	}
	objs := make([]*unstructured.Unstructured, 0, len(set.Names))
	for _, n := range set.Names {
		cm := &unstructured.Unstructured{}
		cm.SetAPIVersion("v1")
		cm.SetKind("ConfigMap")
		cm.SetName(n)
		objs = append(objs, cm)
	}
	return []render.Contribution{{Name: "config", Scope: identity.ScopeHost, Objects: objs}}, nil
}

func hostStack(names string) string {
	return "apiVersion: v1alpha1\nname: shop\nkubernetes:\n  extensions:\n    hostcfg: {names: [" + names + "]}\n" +
		"services:\n  web:\n    image: example.dev/web:1\n"
}

// TestHostScope: the host scope is an ApplySet of its own, on the host,
// pruned and torn down like the workload's.
func TestHostScope(t *testing.T) {
	c := envtest(t)
	const hostNS = "host-system"
	if _, err := c.cs.CoreV1().
		Namespaces().
		Create(t.Context(), &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: hostNS}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	host, err := apply.NewTarget(server.Config, "host-1")
	if err != nil {
		t.Fatal(err)
	}
	host.ParentNamespace = hostNS
	env := identity.Env{Name: "layered"}
	caps := capability.Capabilities{Layered: true}
	p1, s1 := c.build(hostStack("a, b"), env, caps, hostConfig{})
	c.controller(p1.Namespace(), nil)
	targets := apply.Targets{Workload: c.target, Host: host}

	_, err = apply.Apply(t.Context(), p1, s1, apply.Targets{Workload: c.target}, apply.Options{Poll: fast})
	if !errors.Is(err, apply.ErrNoHostTarget) {
		t.Errorf("host units without a host target: %v", err)
	}
	if _, aerr := apply.Apply(t.Context(), p1, s1, targets, apply.Options{Poll: fast}); aerr != nil {
		t.Fatal(aerr)
	}
	parent := c.get(secrets(), hostNS, "rigging-applyset-host")
	if parent == nil {
		t.Fatal("no host parent")
	}
	setID := parent.GetLabels()[identity.ApplySetIDLabel]
	if cm := c.get(configMaps(), hostNS, "b"); cm == nil || cm.GetLabels()[identity.ApplySetPartOfLabel] != setID {
		t.Fatalf("host object b = %v", cm)
	}
	p2, s2 := c.build(hostStack("a"), env, caps, hostConfig{})
	res, err := apply.Apply(t.Context(), p2, s2, targets, apply.Options{Poll: fast})
	if err != nil {
		t.Fatal(err)
	}
	if got := refs(res.Pruned); !slices.Equal(got, []string{"ConfigMap " + hostNS + "/b"}) {
		t.Errorf("pruned = %v", got)
	}
	if _, err := apply.Down(t.Context(), identity.Default(), env, targets, apply.DownOptions{}); err != nil {
		t.Fatal(err)
	}
	if c.get(configMaps(), hostNS, "a") != nil || c.get(secrets(), hostNS, "rigging-applyset-host") != nil {
		t.Error("Down left the host scope")
	}
}

// TestWaitReportsChanges: while a unit waits, a waiting event is sent only
// when its message changes, and the message says what the unit's pods are
// doing, from a watch of them. With no controller the Deployment never
// becomes ready, so the wait goes on until the context ends it.
func TestWaitReportsChanges(t *testing.T) {
	c := envtest(t)
	p, s := c.build(webOnly, identity.Env{Name: "quiet"}, capability.Capabilities{})
	ns := p.Namespace()
	var waiting []string
	opts := apply.Options{Poll: fast, Events: func(e apply.Event) {
		if e.Type != apply.EventWaiting || e.Unit != "web" {
			return
		}
		if len(waiting) == 0 {
			c.pod(ns, "web-abc", "web", "ContainerCreating")
		}
		waiting = append(waiting, e.Message)
	}}
	ctx, cancel := context.WithTimeout(t.Context(), 40*fast)
	defer cancel()
	if _, err := apply.Apply(ctx, p, s, apply.Targets{Workload: c.target}, opts); err == nil {
		t.Fatal("a Deployment with no controller became ready")
	}
	for i := 1; i < len(waiting); i++ {
		if waiting[i] == waiting[i-1] {
			t.Errorf("waiting event %d repeats %q", i, waiting[i])
		}
	}
	if len(waiting) != 2 || !strings.Contains(waiting[1], "pod web-abc container main: ContainerCreating") {
		t.Errorf("waiting = %q, want the wait, then the wait with the pod's state", waiting)
	}
}

// TestWaitKeepsPodStateWhenPodsCannotBeRead: once the wait has said what
// the pods are doing, a pod list that fails, as one cut off by the wait's
// deadline does, does not send a waiting event that drops it.
func TestWaitKeepsPodStateWhenPodsCannotBeRead(t *testing.T) {
	c := envtest(t)
	p, s := c.build(webOnly, identity.Env{Name: "blind"}, capability.Capabilities{})
	ns := p.Namespace()
	var fail atomic.Bool
	target := *c.target
	target.Dynamic = podListFails{Interface: c.target.Dynamic, fail: &fail}
	var waiting []string
	opts := apply.Options{Poll: fast, Events: func(e apply.Event) {
		if e.Type != apply.EventWaiting || e.Unit != "web" {
			return
		}
		if len(waiting) == 0 {
			c.pod(ns, "web-abc", "web", "ContainerCreating")
		}
		if strings.Contains(e.Message, "ContainerCreating") {
			fail.Store(true)
		}
		waiting = append(waiting, e.Message)
	}}
	ctx, cancel := context.WithTimeout(t.Context(), 40*fast)
	defer cancel()
	if _, err := apply.Apply(ctx, p, s, apply.Targets{Workload: &target}, opts); err == nil {
		t.Fatal("a Deployment with no controller became ready")
	}
	if len(waiting) != 2 || !strings.Contains(waiting[1], "pod web-abc container main: ContainerCreating") {
		t.Errorf(
			"waiting = %q, want the wait, then the wait with the pod's state, and nothing once pods cannot be read",
			waiting,
		)
	}
}

// podListFails fails every pod list once fail is set.
type podListFails struct {
	dynamic.Interface
	fail *atomic.Bool
}

func (d podListFails) Resource(gvr schema.GroupVersionResource) dynamic.NamespaceableResourceInterface {
	r := d.Interface.Resource(gvr)
	if gvr.Resource != "pods" {
		return r
	}
	return podResource{NamespaceableResourceInterface: r, fail: d.fail}
}

type podResource struct {
	dynamic.NamespaceableResourceInterface
	fail *atomic.Bool
}

func (r podResource) Namespace(ns string) dynamic.ResourceInterface {
	return podList{ResourceInterface: r.NamespaceableResourceInterface.Namespace(ns), fail: r.fail}
}

type podList struct {
	dynamic.ResourceInterface
	fail *atomic.Bool
}

func (l podList) List(ctx context.Context, o metav1.ListOptions) (*unstructured.UnstructuredList, error) {
	if l.fail.Load() {
		return nil, context.DeadlineExceeded
	}
	return l.ResourceInterface.List(ctx, o)
}

const splitShop = `apiVersion: v1alpha1
name: shop
kubernetes:
  secrets:
    db-password: {generate: {length: 16}}
services:
  web:
    image: example.dev/web:1
    ports: [{container: 3000}]
    secrets:
      DB_PASSWORD: {ref: db-password}
    kubernetes: {namespace: front}
`

// TestServiceNamespace: a service that names a namespace is applied there,
// in a namespace this tool creates and owns, with the Secrets it uses
// copied in; Down deletes that namespace as well as the environment's.
func TestServiceNamespace(t *testing.T) {
	c := envtest(t)
	env := identity.Env{Name: "split"}
	p, s := c.build(splitShop, env, capability.Capabilities{})
	ns, front := p.Namespace(), p.Namespace()+"-front"
	if got := p.Namespaces(); !slices.Equal(got, []string{ns, front}) {
		t.Fatalf("Namespaces = %v", got)
	}
	c.controller(front, nil)
	if _, err := apply.Apply(t.Context(), p, s, apply.Targets{Workload: c.target}, apply.Options{Poll: fast}); err != nil {
		t.Fatal(err)
	}
	live := c.get(gvr("", "namespaces"), "", front)
	if live == nil || live.GetAnnotations()[identity.Default().OwnedNamespaceAnnotation()] != "true" {
		t.Fatalf("the service's namespace was not created as owned: %v", live)
	}
	if c.get(deployments(), front, "web") == nil || c.get(deployments(), ns, "web") != nil {
		t.Error("web is not in its own namespace alone")
	}
	for _, n := range []string{ns, front} {
		if c.get(gvr("", "secrets"), n, "db-password") == nil {
			t.Errorf("db-password is missing from %s", n)
		}
	}
	res, err := apply.Down(t.Context(), identity.Default(), env, apply.Targets{Workload: c.target}, apply.DownOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{ns, front} {
		if !slices.Contains(refs(res.Deleted), "Namespace "+n) {
			t.Errorf("Namespace %s was not deleted: %v", n, refs(res.Deleted))
		}
	}
	if c.get(deployments(), front, "web") != nil {
		t.Error("web remains")
	}
}

// TestServiceNamespaceProtected: a service namespace the caller reserves
// stops Apply before anything is written.
func TestServiceNamespaceProtected(t *testing.T) {
	c := envtest(t)
	p, s := c.build(splitShop, identity.Env{Name: "guarded"}, capability.Capabilities{})
	front := p.Namespace() + "-front"
	_, err := apply.Apply(t.Context(), p, s, apply.Targets{Workload: c.target}, apply.Options{
		Poll: fast, Protect: func(n string) bool { return n == front },
	})
	var pe *apply.ProtectedError
	if !errors.As(err, &pe) || pe.Namespace != front {
		t.Fatalf("got %v, want a *ProtectedError for %s", err, front)
	}
	if c.get(gvr("", "namespaces"), "", p.Namespace()) != nil {
		t.Error("the environment's namespace was created")
	}
}

const leaseShop = `apiVersion: v1alpha1
name: shop
services:
  web:
    image: example.dev/web:1
    ports: [{container: 3000}]
    kubernetes: {leases: {hold: [web-active], namespace: coord}}
`

// TestLeaseGrants: a service granted Leases gets its ServiceAccount, and a
// Role and RoleBinding in the Leases' namespace, which Apply creates; its
// pod runs as that ServiceAccount, and Down removes all of it.
func TestLeaseGrants(t *testing.T) {
	c := envtest(t)
	env := identity.Env{Name: "leases"}
	p, s := c.build(leaseShop, env, capability.Capabilities{})
	ns, coord := p.Namespace(), p.Namespace()+"-coord"
	c.controller(ns, nil)
	if _, err := apply.Apply(t.Context(), p, s, apply.Targets{Workload: c.target}, apply.Options{Poll: fast}); err != nil {
		t.Fatal(err)
	}
	if c.get(gvr("", "serviceaccounts"), ns, "web") == nil {
		t.Error("no ServiceAccount web")
	}
	for _, r := range []string{"roles", "rolebindings"} {
		if c.get(gvr("rbac.authorization.k8s.io", r), coord, "web-leases") == nil {
			t.Errorf("no %s web-leases in %s", r, coord)
		}
	}
	d := c.get(deployments(), ns, "web")
	if sa, _, _ := unstructured.NestedString(d.Object, "spec", "template", "spec", "serviceAccountName"); sa != "web" {
		t.Errorf("serviceAccountName = %q", sa)
	}
	if _, err := apply.Down(
		t.Context(),
		identity.Default(),
		env,
		apply.Targets{Workload: c.target},
		apply.DownOptions{},
	); err != nil {
		t.Fatal(err)
	}
	if c.get(gvr("rbac.authorization.k8s.io", "roles"), coord, "web-leases") != nil {
		t.Error("the Role remains")
	}
}
