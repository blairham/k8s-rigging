// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package apply

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/watch"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"

	"github.com/blairham/k8s-rigging/identity"
	"github.com/blairham/k8s-rigging/render"
)

// These tests drive the readiness wait through the fake dynamic client's
// watch: every step is an event the test sends, so nothing sleeps and no
// test waits on a clock.

type fixedMapper struct{ *meta.DefaultRESTMapper }

func (fixedMapper) Reset() {}

// waitHarness is one scope on a fake cluster whose watches the test feeds
// by hand.
type waitHarness struct {
	t   *testing.T
	dyn *dynamicfake.FakeDynamicClient
	s   *scopeRun
	// events receives what the wait reports, as it reports it.
	events chan Event
	// opened receives, per resource, the resourceVersion each watch was
	// opened at.
	opened map[string]chan string
	// watchers are handed out, per resource, one per watch opened. Only the
	// test goroutine queues them, and only before the wait starts.
	watchers map[string][]*watch.RaceFreeFakeWatcher
	// done is closed when the wait returns, with err.
	done chan struct{}
	err  error
}

func newWaitHarness(t *testing.T) *waitHarness {
	t.Helper()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{
			{Group: "apps", Version: "v1", Resource: "deployments"}: "DeploymentList",
			{Version: "v1", Resource: "services"}:                   "ServiceList",
			{Version: "v1", Resource: "pods"}:                       "PodList",
		},
	)
	m := meta.NewDefaultRESTMapper(nil)
	m.Add(schema.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"}, meta.RESTScopeNamespace)
	m.Add(schema.GroupVersionKind{Version: "v1", Kind: "Service"}, meta.RESTScopeNamespace)
	h := &waitHarness{
		t: t, dyn: dyn, events: make(chan Event, 32), done: make(chan struct{}),
		opened:   map[string]chan string{"deployments": make(chan string, 8), "pods": make(chan string, 8)},
		watchers: map[string][]*watch.RaceFreeFakeWatcher{},
	}
	dyn.PrependWatchReactor("*", func(a clienttesting.Action) (bool, watch.Interface, error) {
		res := a.GetResource().Resource
		queue := h.watchers[res]
		if len(queue) == 0 {
			t.Errorf("an unexpected watch of %s", res)
			return true, watch.NewRaceFreeFake(), nil
		}
		w := queue[0]
		h.watchers[res] = queue[1:]
		wa, _ := a.(clienttesting.WatchAction) //nolint:errcheck // a watch reactor gets watch actions
		h.opened[res] <- wa.GetWatchRestrictions().ResourceVersion
		return true, w, nil
	})
	a := newRun(identity.Default(), identity.Env{Name: "demo"}, Options{Events: func(e Event) { h.events <- e }})
	h.s = a.scope(&Target{Dynamic: dyn, Mapper: fixedMapper{m}}, identity.ScopeWorkload, "demo")
	return h
}

// watcher queues a watcher for the next watch of resource.
func (h *waitHarness) watcher(resource string) *watch.RaceFreeFakeWatcher {
	w := watch.NewRaceFreeFake()
	h.watchers[resource] = append(h.watchers[resource], w)
	return w
}

// start runs the wait in the background; result returns what it returned.
func (h *waitHarness) start(ctx context.Context, u unit, applied []*unstructured.Unstructured, deadline time.Time) {
	go func() {
		h.err = h.s.wait(ctx, u, applied, deadline)
		close(h.done)
	}()
}

func (h *waitHarness) result() error {
	<-h.done
	return h.err
}

// recv returns the next value of ch. A wait that ended without sending one
// fails the test at once, instead of leaving it blocked.
func recv[T any](h *waitHarness, ch chan T, what string) T {
	h.t.Helper()
	select {
	case v := <-ch:
		return v
	case <-h.done:
		// What the wait sent before it returned is in ch by now.
		select {
		case v := <-ch:
			return v
		default:
		}
		h.t.Fatalf("no %s: the wait ended with %v", what, h.err)
		var zero T
		return zero
	}
}

// next returns the next event the wait reports.
func (h *waitHarness) next() Event {
	h.t.Helper()
	return recv(h, h.events, "event")
}

func (h *waitHarness) watchOpenedAt(resource string) string {
	h.t.Helper()
	return recv(h, h.opened[resource], "watch of "+resource)
}

func (h *waitHarness) count(verb string) int {
	n := 0
	for _, a := range h.dyn.Actions() {
		if a.GetVerb() == verb {
			n++
		}
	}
	return n
}

func object(apiVersion, kind, rv string) *unstructured.Unstructured {
	o := &unstructured.Unstructured{Object: map[string]any{"apiVersion": apiVersion, "kind": kind}}
	o.SetName("web")
	o.SetNamespace("demo")
	o.SetResourceVersion(rv)
	return o
}

// deployment is web's Deployment at rv: rolled out when ready, else not yet
// seen by its controller.
func deployment(rv string, ready bool) *unstructured.Unstructured {
	o := object("apps/v1", "Deployment", rv)
	o.SetGeneration(1)
	status := map[string]any{"observedGeneration": int64(0)}
	if ready {
		status = map[string]any{
			"observedGeneration": int64(1), "replicas": int64(1),
			"updatedReplicas": int64(1), "availableReplicas": int64(1),
		}
	}
	o.Object["spec"] = map[string]any{"replicas": int64(1)}
	o.Object["status"] = status
	return o
}

func webUnit(service string) unit {
	return unit{
		name: "web", service: service, readiness: render.ReadyRollout, timeout: time.Hour,
		objects: []*unstructured.Unstructured{object("v1", "Service", ""), deployment("", false)},
	}
}

func later() time.Time { return time.Now().Add(time.Hour) }

const unobserved = "Deployment.apps demo/web: waiting for the controller to see the change"

// TestWaitWatchesFromTheAppliedObject: the wait reads nothing right after
// the apply. The objects exist nowhere the client could read them, as just
// after a server-side apply to a fresh cluster: the Service is ready as the
// apply returned it, and the Deployment is watched from the
// resourceVersion the apply returned and is ready once it appears on the
// watch.
func TestWaitWatchesFromTheAppliedObject(t *testing.T) {
	h := newWaitHarness(t)
	w := h.watcher("deployments")
	applied := []*unstructured.Unstructured{object("v1", "Service", "3"), deployment("4", false)}
	h.start(t.Context(), webUnit(""), applied, later())

	if e := h.next(); e.Type != EventWaiting || e.Message != unobserved {
		t.Errorf("first event = %+v, want waiting %q", e, unobserved)
	}
	if rv := h.watchOpenedAt("deployments"); rv != "4" {
		t.Errorf("watch opened at %q, want the applied resourceVersion 4", rv)
	}
	w.Add(deployment("6", true))
	if err := h.result(); err != nil {
		t.Fatalf("wait: %v", err)
	}
	if e := h.next(); e.Type != EventReady {
		t.Errorf("last event = %+v, want ready", e)
	}
	if n := h.count("get"); n != 0 {
		t.Errorf("the wait read objects %d times", n)
	}
}

// TestWaitResumesAfterGone: a watch whose resourceVersion has expired ends
// with 410 Gone; the wait lists again and watches from the listed version.
func TestWaitResumesAfterGone(t *testing.T) {
	h := newWaitHarness(t)
	first, second := h.watcher("deployments"), h.watcher("deployments")
	h.dyn.PrependReactor("list", "deployments", func(clienttesting.Action) (bool, runtime.Object, error) {
		l := &unstructured.UnstructuredList{Object: map[string]any{"apiVersion": "apps/v1", "kind": "DeploymentList"}}
		l.SetResourceVersion("9")
		l.Items = []unstructured.Unstructured{*deployment("8", false)}
		return true, l, nil
	})
	applied := []*unstructured.Unstructured{object("v1", "Service", "3"), deployment("4", false)}
	h.start(t.Context(), webUnit(""), applied, later())

	h.next() // waiting
	if rv := h.watchOpenedAt("deployments"); rv != "4" {
		t.Errorf("first watch opened at %q, want 4", rv)
	}
	first.Error(&apierrors.NewResourceExpired("too old resource version: 4").ErrStatus)
	if rv := h.watchOpenedAt("deployments"); rv != "9" {
		t.Errorf("resumed watch opened at %q, want the listed version 9", rv)
	}
	second.Modify(deployment("10", true))
	if err := h.result(); err != nil {
		t.Fatalf("wait after a 410: %v", err)
	}
	if e := h.next(); e.Type != EventReady {
		t.Errorf("event after the resume = %+v, want ready: the waiting message did not change", e)
	}
	if n := h.count("list"); n != 1 {
		t.Errorf("listed %d times, want once, for the 410", n)
	}
}

// TestWaitDeadlineIsACeiling: the deadline only ends a wait that is still
// waiting, and the error says what for.
func TestWaitDeadlineIsACeiling(t *testing.T) {
	h := newWaitHarness(t)
	h.watcher("deployments")
	applied := []*unstructured.Unstructured{object("v1", "Service", "3"), deployment("4", false)}
	h.start(t.Context(), webUnit(""), applied, time.Now())
	err := h.result()
	var nr *NotReadyError
	if !errors.As(err, &nr) || nr.Unit != "web" || nr.Waiting != unobserved || nr.Cause != nil {
		t.Fatalf("wait past its deadline = %v, want web not ready, waiting %q", err, unobserved)
	}
}

// TestWaitStopsWithItsCaller: a caller that gives up gets its own error,
// not a NotReadyError.
func TestWaitStopsWithItsCaller(t *testing.T) {
	h := newWaitHarness(t)
	h.watcher("deployments")
	ctx, cancel := context.WithCancel(t.Context())
	applied := []*unstructured.Unstructured{object("v1", "Service", "3"), deployment("4", false)}
	h.start(ctx, webUnit(""), applied, later())
	h.next()
	h.watchOpenedAt("deployments")
	cancel()
	if err := h.result(); !errors.Is(err, context.Canceled) {
		t.Errorf("wait after its caller gave up = %v, want context.Canceled", err)
	}
}

// TestWaitReportsPodsFromTheirWatch: what the unit's pods do arrives on a
// watch of them, and changes the waiting message.
func TestWaitReportsPodsFromTheirWatch(t *testing.T) {
	h := newWaitHarness(t)
	pods, deploy := h.watcher("pods"), h.watcher("deployments")
	applied := []*unstructured.Unstructured{object("v1", "Service", "3"), deployment("4", false)}
	h.start(t.Context(), webUnit("web"), applied, later())

	h.watchOpenedAt("pods")
	if e := h.next(); e.Message != unobserved {
		t.Errorf("first waiting = %q", e.Message)
	}
	pod := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "Pod",
		"metadata": map[string]any{"name": "web-1", "namespace": "demo", "resourceVersion": "5"},
		"status": map[string]any{"containerStatuses": []any{map[string]any{
			"name": "main", "state": map[string]any{"waiting": map[string]any{"reason": "ErrImagePull", "message": "m"}},
		}}},
	}}
	pods.Add(pod)
	want := unobserved + " (pod web-1 container main: ErrImagePull"
	if e := h.next(); e.Type != EventWaiting || !strings.Contains(e.Message, want) {
		t.Errorf("waiting after the pod's event = %+v, want %q", e, want)
	}
	h.watchOpenedAt("deployments")
	deploy.Modify(deployment("6", true))
	if err := h.result(); err != nil {
		t.Fatalf("wait: %v", err)
	}
}
