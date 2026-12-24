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
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"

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

// wait polls u's objects until all are ready, one is failed, or deadline
// passes. It reports waiting only when what it waits for changes, and says
// what the unit's pods are doing.
func (s *scopeRun) wait(ctx context.Context, u unit, deadline time.Time) error {
	if u.readiness == render.ReadyExists || u.readiness == "" {
		return nil
	}
	wctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	last, act := "", ""
	for {
		ready, waiting, cause, err := s.check(wctx, u)
		switch {
		case err != nil && ctx.Err() == nil && wctx.Err() != nil:
			return s.notReady(ctx, u, waiting, nil)
		case err != nil:
			return err
		case cause != nil:
			return s.notReady(ctx, u, "", cause)
		case ready:
			s.emit(Event{Type: EventReady, Scope: s.scope, Unit: u.name})
			return nil
		}
		// A pod listing that fails, as one cut off by the deadline does, says
		// nothing new about the pods: keep what was last read.
		if a, ok := s.activity(wctx, u); ok {
			act = a
		}
		if act != "" {
			waiting += " (" + act + ")"
		}
		if waiting != last {
			s.emit(Event{Type: EventWaiting, Scope: s.scope, Unit: u.name, Message: waiting})
			last = waiting
		}
		if err := sleep(wctx, s.opts.Poll); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return s.notReady(ctx, u, waiting, nil)
		}
	}
}

// check reads each object of u and reports the first not ready.
func (s *scopeRun) check(ctx context.Context, u unit) (ready bool, waiting string, cause, err error) {
	for _, o := range u.objects {
		gvk := o.GroupVersionKind()
		ri, _, rerr := s.resource(gvk.GroupKind(), gvk.Version, o.GetNamespace())
		if rerr != nil {
			return false, "", nil, rerr
		}
		live, gerr := ri.Get(ctx, o.GetName(), metav1.GetOptions{})
		if gerr != nil {
			return false, "", nil, wrap("reading", refOf(o), gerr)
		}
		ok, w, c := Ready(live)
		if c != nil {
			return false, "", fmt.Errorf("%s: %w", refOf(o), c), nil
		}
		if !ok {
			return false, refOf(o).String() + ": " + w, nil, nil
		}
	}
	return true, "", nil, nil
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
	sel := labels.SelectorFromSet(s.id.SelectorLabels(u.service)).String()
	list, err := s.t.Dynamic.Resource(schema.GroupVersionResource{Version: "v1", Resource: "pods"}).
		Namespace(u.objects[0].GetNamespace()).List(ctx, metav1.ListOptions{LabelSelector: sel})
	if err != nil {
		return nil, err
	}
	pods := make([]corev1.Pod, 0, len(list.Items))
	for _, item := range list.Items {
		var p corev1.Pod
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(item.Object, &p); err == nil {
			pods = append(pods, p)
		}
	}
	slices.SortFunc(pods, func(a, b corev1.Pod) int { return compare(a.Name, b.Name) })
	return pods, nil
}

// activity says what u's pods are doing while it waits: the first problem
// PodProblems finds, else the first container still waiting and why (such
// as ContainerCreating while its image is pulled). Empty when there is
// nothing to say. It reports false when the pods cannot be read, and the
// wait then keeps what it last read: a wait is not failed for what is only
// a progress message, and a read cut off by the deadline is no news.
func (s *scopeRun) activity(ctx context.Context, u unit) (string, bool) {
	pods, err := s.pods(ctx, u)
	if err != nil {
		return "", false
	}
	if pp := PodProblems(pods); len(pp) > 0 {
		return pp[0].String(), true
	}
	for _, p := range pods {
		for _, cs := range slices.Concat(p.Status.InitContainerStatuses, p.Status.ContainerStatuses) {
			if w := cs.State.Waiting; w != nil && w.Reason != "" {
				return PodProblem{Pod: p.Name, Container: cs.Name, Reason: w.Reason, Message: w.Message}.String(), true
			}
		}
	}
	return "", true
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
