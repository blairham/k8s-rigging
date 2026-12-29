// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package apply

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

	"github.com/blairham/k8s-rigging/render"
)

// Ready reports whether a live object is done: a Deployment or StatefulSet
// fully rolled out, a Job complete, a CustomResourceDefinition established.
// Any other kind is ready once it exists. When it is not ready, waiting
// says what it is waiting for; err is set when it never will be, such as a
// failed Job.
func Ready(o *unstructured.Unstructured) (ready bool, waiting string, err error) {
	gk := o.GroupVersionKind().GroupKind()
	switch gk {
	case schema.GroupKind{Group: "apps", Kind: "Deployment"}:
		return deploymentReady(o)
	case schema.GroupKind{Group: "apps", Kind: "StatefulSet"}:
		return statefulSetReady(o)
	case schema.GroupKind{Group: "batch", Kind: "Job"}:
		return jobReady(o)
	case schema.GroupKind{Group: "apiextensions.k8s.io", Kind: "CustomResourceDefinition"}:
		if c, ok := condition(o, "Established"); ok && c.status == condTrue {
			return true, "", nil
		}
		return false, "waiting for it to be established", nil
	default:
		return true, "", nil
	}
}

func num(o *unstructured.Unstructured, fields ...string) int64 {
	n, _, _ := unstructured.NestedInt64(o.Object, fields...) //nolint:errcheck // absent is zero
	return n
}

func str(o *unstructured.Unstructured, fields ...string) string {
	s, _, _ := unstructured.NestedString(o.Object, fields...) //nolint:errcheck // absent is empty
	return s
}

func desiredReplicas(o *unstructured.Unstructured) int64 {
	n, found, err := unstructured.NestedInt64(o.Object, "spec", "replicas")
	if !found || err != nil {
		return 1
	}
	return n
}

func observed(o *unstructured.Unstructured) bool {
	return num(o, "status", "observedGeneration") >= o.GetGeneration()
}

func deploymentReady(o *unstructured.Unstructured) (bool, string, error) {
	if !observed(o) {
		return false, "waiting for the controller to see the change", nil
	}
	if c, ok := condition(o, "Progressing"); ok && c.reason == "ProgressDeadlineExceeded" {
		return false, "", fmt.Errorf("rollout stalled: %s", c.message)
	}
	want := desiredReplicas(o)
	updated := num(o, "status", "updatedReplicas")
	total := num(o, "status", "replicas")
	available := num(o, "status", "availableReplicas")
	switch {
	case updated < want:
		return false, fmt.Sprintf("%d of %d replicas updated", updated, want), nil
	case total > updated:
		return false, fmt.Sprintf("%d old replicas still running", total-updated), nil
	case available < want:
		return false, fmt.Sprintf("%d of %d replicas available", available, want), nil
	}
	return true, "", nil
}

func statefulSetReady(o *unstructured.Unstructured) (bool, string, error) {
	if !observed(o) {
		return false, "waiting for the controller to see the change", nil
	}
	want := desiredReplicas(o)
	ready := num(o, "status", "readyReplicas")
	updated := num(o, "status", "updatedReplicas")
	switch {
	case updated < want:
		return false, fmt.Sprintf("%d of %d replicas updated", updated, want), nil
	case ready < want:
		return false, fmt.Sprintf("%d of %d replicas ready", ready, want), nil
	}
	if cur, upd := str(o, "status", "currentRevision"), str(o, "status", "updateRevision"); upd != "" && cur != upd {
		return false, "waiting for the update to finish", nil
	}
	return true, "", nil
}

func jobReady(o *unstructured.Unstructured) (bool, string, error) {
	if c, ok := condition(o, "Failed"); ok && c.status == condTrue {
		return false, "", fmt.Errorf("the job failed: %s: %s", c.reason, c.message)
	}
	if c, ok := condition(o, "Complete"); ok && c.status == condTrue {
		return true, "", nil
	}
	return false, "waiting for the job to complete", nil
}

type cond struct{ status, reason, message string }

func condition(o *unstructured.Unstructured, typ string) (cond, bool) {
	list, _, _ := unstructured.NestedSlice(o.Object, "status", "conditions") //nolint:errcheck // absent is none
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok || m["type"] != typ {
			continue
		}
		s := func(k string) string {
			if v, ok := m[k].(string); ok {
				return v
			}
			return ""
		}
		return cond{status: s("status"), reason: s("reason"), message: s("message")}, true
	}
	return cond{}, false
}

// wait waits until u's objects are all ready, one is failed, or deadline
// passes. It never reads an object right after applying it: it starts from
// applied, the objects as the server applied them, and watches each from
// its resourceVersion, judging it with Ready on every event. The deadline
// is only the ceiling for a failure. It reports waiting only when what it
// waits for changes, and says what the unit's pods are doing, from a watch
// on them.
func (s *scopeRun) wait(ctx context.Context, u unit, applied []*unstructured.Unstructured, deadline time.Time) error {
	if u.readiness == render.ReadyExists || u.readiness == "" {
		return nil
	}
	wctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	w := &waiter{scopeRun: s, u: u, ctx: ctx, wctx: wctx}
	w.pods = s.followPods(wctx, u)
	defer func() { w.pods.stop() }()
	for i, o := range u.objects {
		var seed *unstructured.Unstructured
		if i < len(applied) {
			seed = applied[i]
		}
		if err := w.until(o, seed); err != nil {
			return err
		}
	}
	s.emit(Event{Type: EventReady, Scope: s.scope, Unit: u.name})
	return nil
}

// waiter is one unit's wait.
type waiter struct {
	ctx  context.Context
	wctx context.Context
	*scopeRun
	pods *follower
	last string
	act  string
	u    unit
}

// until waits for o to be ready, from seed, o as the server applied it, or
// from a list when there is none.
func (w *waiter) until(o, seed *unstructured.Unstructured) error {
	ref := refOf(o)
	gvk := o.GroupVersionKind()
	ri, _, err := w.resource(gvk.GroupKind(), gvk.Version, o.GetNamespace())
	if err != nil {
		return err
	}
	f := newFollower(ri, metav1.ListOptions{
		FieldSelector: fields.OneTermEqualSelector("metadata.name", o.GetName()).String(),
	}, o.GetName())
	defer f.stop()
	if seed != nil && seed.GetName() == o.GetName() && seed.GetResourceVersion() != "" {
		f.seed(seed)
	} else if err := f.list(w.wctx); err != nil {
		return w.failed("", wrap("reading", ref, err))
	}
	for {
		ready, waiting, err := w.observe(ref, f.items[o.GetName()])
		if ready || err != nil {
			return err
		}
		if err := w.next(ref, f, waiting); err != nil {
			return err
		}
	}
}

// observe evaluates live (nil while it does not exist), emits the waiting
// message when it changed, and reports whether o is ready, or why it never
// will be.
func (w *waiter) observe(ref Ref, live *unstructured.Unstructured) (ready bool, waiting string, err error) {
	waiting = ref.String() + ": waiting for it to exist"
	if live != nil {
		ok, msg, cause := Ready(live)
		if cause != nil {
			return false, "", w.notReady(w.ctx, w.u, "", fmt.Errorf("%s: %w", ref, cause))
		}
		if ok {
			return true, "", nil
		}
		waiting = ref.String() + ": " + msg
	}
	if w.pods != nil {
		w.act = activity(toPods(w.pods.items))
	}
	if w.act != "" {
		waiting += " (" + w.act + ")"
	}
	if waiting != w.last {
		w.emit(Event{Type: EventWaiting, Scope: w.scope, Unit: w.u.name, Message: waiting})
		w.last = waiting
	}
	return false, waiting, nil
}

// next waits for the next event of f or of the unit's pods. Losing the pods'
// watch only stops the activity text.
func (w *waiter) next(ref Ref, f *follower, waiting string) error {
	if f.w == nil {
		if err := f.start(w.wctx); err != nil {
			return w.failed(waiting, wrap("watching", ref, err))
		}
	}
	select {
	case <-w.wctx.Done():
		return w.failed(waiting, w.wctx.Err())
	case ev, ok := <-f.events():
		if err := f.handle(w.wctx, ev, ok); err != nil {
			return w.failed(waiting, wrap("watching", ref, err))
		}
	case ev, ok := <-w.pods.events():
		if err := w.pods.handle(w.wctx, ev, ok); err != nil {
			w.pods.stop()
			w.pods = nil
		}
	}
	return nil
}

// failed returns err, or, once the deadline has passed, the unit's
// NotReadyError: an error caused by the deadline is the deadline's.
func (w *waiter) failed(waiting string, err error) error {
	switch {
	case w.ctx.Err() != nil:
		return w.ctx.Err()
	case w.wctx.Err() != nil:
		return w.notReady(w.ctx, w.u, waiting, nil)
	}
	return err
}

// followPods lists u's pods and watches them from that list; nil for a unit
// that is no service's, or when its pods cannot be read.
func (s *scopeRun) followPods(ctx context.Context, u unit) *follower {
	if u.service == "" || len(u.objects) == 0 {
		return nil
	}
	f := newFollower(s.podClient(u), s.podSelector(u), "")
	if err := f.list(ctx); err != nil {
		return nil
	}
	if err := f.start(ctx); err != nil {
		return nil
	}
	return f
}

// notReady builds the error, with what the unit's pods report.
func (s *scopeRun) notReady(ctx context.Context, u unit, waiting string, cause error) error {
	e := &NotReadyError{Scope: s.scope, Unit: u.name, Waiting: waiting, Cause: cause}
	pods, err := s.pods(ctx, u)
	if err != nil {
		return errors.Join(e, &ScanError{Err: err})
	}
	e.Pods = PodProblems(pods)
	return e
}

// pods lists the pods of u's service; none for a unit that is no service's.
func (s *scopeRun) pods(ctx context.Context, u unit) ([]corev1.Pod, error) {
	if u.service == "" || len(u.objects) == 0 {
		return nil, nil
	}
	list, err := s.podClient(u).List(ctx, s.podSelector(u))
	if err != nil {
		return nil, err
	}
	items := make(map[string]*unstructured.Unstructured, len(list.Items))
	for i := range list.Items {
		items[list.Items[i].GetName()] = &list.Items[i]
	}
	return toPods(items), nil
}

func (s *scopeRun) podClient(u unit) dynamic.ResourceInterface {
	return s.t.Dynamic.Resource(schema.GroupVersionResource{Version: "v1", Resource: "pods"}).
		Namespace(u.objects[0].GetNamespace())
}

func (s *scopeRun) podSelector(u unit) metav1.ListOptions {
	return metav1.ListOptions{LabelSelector: labels.SelectorFromSet(s.id.SelectorLabels(u.service)).String()}
}

// toPods converts what a pod list or watch read, sorted by name.
func toPods(items map[string]*unstructured.Unstructured) []corev1.Pod {
	pods := make([]corev1.Pod, 0, len(items))
	for _, item := range items {
		var p corev1.Pod
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(item.Object, &p); err == nil {
			pods = append(pods, p)
		}
	}
	slices.SortFunc(pods, func(a, b corev1.Pod) int { return compare(a.Name, b.Name) })
	return pods
}

// activity says what pods are doing while their unit waits: the first
// problem PodProblems finds, else the first container still waiting and why
// (such as ContainerCreating while its image is pulled). Empty when there
// is nothing to say.
func activity(pods []corev1.Pod) string {
	if pp := PodProblems(pods); len(pp) > 0 {
		return pp[0].String()
	}
	for _, p := range pods {
		for _, cs := range slices.Concat(p.Status.InitContainerStatuses, p.Status.ContainerStatuses) {
			if w := cs.State.Waiting; w != nil && w.Reason != "" {
				return PodProblem{Pod: p.Name, Container: cs.Name, Reason: w.Reason, Message: w.Message}.String()
			}
		}
	}
	return ""
}

// PodProblems lists what pods report as wrong: a container waiting for a
// reason other than starting up (an image that cannot be pulled, a crash
// loop), a container that exited with an error, and a pod that cannot be
// scheduled. Sorted by pod and container.
func PodProblems(pods []corev1.Pod) []PodProblem {
	var out []PodProblem
	for _, p := range pods {
		for _, c := range p.Status.Conditions {
			if c.Type == corev1.PodScheduled && c.Status == corev1.ConditionFalse {
				out = append(out, PodProblem{Pod: p.Name, Reason: c.Reason, Message: c.Message})
			}
		}
		for _, cs := range slices.Concat(p.Status.InitContainerStatuses, p.Status.ContainerStatuses) {
			if pp, ok := containerProblem(p.Name, cs); ok {
				out = append(out, pp)
			}
		}
	}
	slices.SortFunc(out, func(a, b PodProblem) int {
		if a.Pod != b.Pod {
			return compare(a.Pod, b.Pod)
		}
		return compare(a.Container, b.Container)
	})
	return out
}

func compare(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func containerProblem(pod string, cs corev1.ContainerStatus) (PodProblem, bool) {
	if w := cs.State.Waiting; w != nil && w.Reason != "ContainerCreating" && w.Reason != "PodInitializing" {
		return PodProblem{Pod: pod, Container: cs.Name, Reason: w.Reason, Message: w.Message}, true
	}
	if t := cs.State.Terminated; t != nil && t.ExitCode != 0 {
		return PodProblem{
			Pod:       pod,
			Container: cs.Name,
			Reason:    t.Reason,
			Message:   fmt.Sprintf("exited with %d", t.ExitCode),
		}, true
	}
	return PodProblem{}, false
}
