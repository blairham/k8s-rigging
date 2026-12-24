// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package apply_test

import (
	"errors"
	"reflect"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"github.com/blairham/k8s-rigging/apply"
	"github.com/blairham/k8s-rigging/capability"
	"github.com/blairham/k8s-rigging/identity"
)

func obj(apiVersion, kind string, gen int64, spec, status map[string]any) *unstructured.Unstructured {
	o := &unstructured.Unstructured{
		Object: map[string]any{"apiVersion": apiVersion, "kind": kind, "spec": spec, "status": status},
	}
	o.SetName("x")
	o.SetGeneration(gen)
	return o
}

func conds(c ...map[string]any) []any {
	out := make([]any, 0, len(c))
	for _, x := range c {
		out = append(out, x)
	}
	return out
}

func TestReady(t *testing.T) {
	two := map[string]any{"replicas": int64(2)}
	for _, tt := range []struct {
		o       *unstructured.Unstructured
		name    string
		waiting string
		ready   bool
		failed  bool
	}{
		{
			name: "deployment unobserved", o: obj("apps/v1", "Deployment", 2, two, map[string]any{"observedGeneration": int64(1)}),
			waiting: "waiting for the controller to see the change",
		},
		{
			name: "deployment updating", o: obj("apps/v1", "Deployment", 1, two, map[string]any{"observedGeneration": int64(1), "updatedReplicas": int64(1)}),
			waiting: "1 of 2 replicas updated",
		},
		{name: "deployment old replicas", o: obj("apps/v1", "Deployment", 1, two, map[string]any{
			"observedGeneration": int64(1), "updatedReplicas": int64(2), "replicas": int64(3), "availableReplicas": int64(2),
		}), waiting: "1 old replicas still running"},
		{name: "deployment unavailable", o: obj("apps/v1", "Deployment", 1, two, map[string]any{
			"observedGeneration": int64(1), "updatedReplicas": int64(2), "replicas": int64(2), "availableReplicas": int64(1),
		}), waiting: "1 of 2 replicas available"},
		{name: "deployment done, replicas default to one", o: obj("apps/v1", "Deployment", 1, map[string]any{}, map[string]any{
			"observedGeneration": int64(1), "updatedReplicas": int64(1), "replicas": int64(1), "availableReplicas": int64(1),
		}), ready: true},
		{name: "deployment stalled", o: obj("apps/v1", "Deployment", 1, two, map[string]any{
			"observedGeneration": int64(1), "conditions": conds(map[string]any{"type": "Progressing", "status": "False", "reason": "ProgressDeadlineExceeded"}),
		}), failed: true},
		{name: "statefulset revision", o: obj("apps/v1", "StatefulSet", 1, two, map[string]any{
			"observedGeneration": int64(1), "updatedReplicas": int64(2), "readyReplicas": int64(2), "currentRevision": "a", "updateRevision": "b",
		}), waiting: "waiting for the update to finish"},
		{name: "statefulset ready", o: obj("apps/v1", "StatefulSet", 1, two, map[string]any{
			"observedGeneration": int64(1), "updatedReplicas": int64(2), "readyReplicas": int64(2), "currentRevision": "b", "updateRevision": "b",
		}), ready: true},
		{name: "job running", o: obj("batch/v1", "Job", 1, nil, map[string]any{}), waiting: "waiting for the job to complete"},
		{name: "job complete", o: obj("batch/v1", "Job", 1, nil, map[string]any{
			"conditions": conds(map[string]any{"type": "Complete", "status": "True"}),
		}), ready: true},
		{name: "job failed", o: obj("batch/v1", "Job", 1, nil, map[string]any{
			"conditions": conds(map[string]any{"type": "Failed", "status": "True", "reason": "DeadlineExceeded"}),
		}), failed: true},
		{
			name: "crd pending", o: obj("apiextensions.k8s.io/v1", "CustomResourceDefinition", 1, nil, map[string]any{}),
			waiting: "waiting for it to be established",
		},
		{name: "configmap", o: obj("v1", "ConfigMap", 1, nil, nil), ready: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ready, waiting, err := apply.Ready(tt.o)
			if ready != tt.ready || waiting != tt.waiting || (err != nil) != tt.failed {
				t.Errorf("Ready = %v %q %v, want %v %q failed=%v", ready, waiting, err, tt.ready, tt.waiting, tt.failed)
			}
		})
	}
}

func TestPodProblems(t *testing.T) {
	pod := func(name string, cs ...corev1.ContainerStatus) corev1.Pod {
		return corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name}, Status: corev1.PodStatus{ContainerStatuses: cs}}
	}
	waiting := func(c, reason string) corev1.ContainerStatus {
		return corev1.ContainerStatus{
			Name:  c,
			State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: reason, Message: "m"}},
		}
	}
	unschedulable := pod("c")
	unschedulable.Status.Conditions = []corev1.PodCondition{
		{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: "Unschedulable", Message: "no nodes"},
	}
	got := apply.PodProblems([]corev1.Pod{
		pod("b", waiting("main", "ErrImagePull"), waiting("side", "ContainerCreating")),
		pod(
			"a",
			corev1.ContainerStatus{
				Name:  "main",
				State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 2, Reason: "Error"}},
			},
		),
		pod(
			"d",
			corev1.ContainerStatus{
				Name:  "main",
				State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 0}},
			},
		),
		unschedulable,
	})
	want := []apply.PodProblem{
		{Pod: "a", Container: "main", Reason: "Error", Message: "exited with 2"},
		{Pod: "b", Container: "main", Reason: "ErrImagePull", Message: "m"},
		{Pod: "c", Reason: "Unschedulable", Message: "no nodes"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v", got)
	}
}

// TestRefusals needs no cluster: each is refused before any request.
func TestRefusals(t *testing.T) {
	c := &cluster{t: t}
	p, s := c.build(webOnly, identity.Env{Name: "demo"}, capability.Capabilities{})
	if _, err := apply.Apply(t.Context(), nil, nil, apply.Targets{}, apply.Options{}); !errors.Is(err, apply.ErrNilPlan) {
		t.Errorf("nil plan: %v", err)
	}
	if _, err := apply.Apply(t.Context(), p, s, apply.Targets{}, apply.Options{}); !errors.Is(err, apply.ErrNoTarget) {
		t.Errorf("no target: %v", err)
	}
	_, err := apply.Apply(t.Context(), p, s, apply.Targets{Workload: &apply.Target{ClusterID: "other"}}, apply.Options{})
	if me := asA[*apply.ClusterMismatchError](t, err); me.Plan != "cluster-1" || me.Cluster != "other" {
		t.Errorf("mismatch = %v", me)
	}
	host := &apply.Target{}
	_, err = apply.Apply(
		t.Context(),
		p,
		s,
		apply.Targets{Workload: &apply.Target{ClusterID: "cluster-1"}, Host: host},
		apply.Options{},
	)
	if !errors.Is(err, apply.ErrNoParentNamespace) {
		t.Errorf("host without a parent namespace: %v", err)
	}
}

// brokenDiscovery answers part of discovery, as when an aggregated API is
// down.
type brokenDiscovery struct{ discovery.DiscoveryInterface }

func (brokenDiscovery) ServerPreferredResources() ([]*metav1.APIResourceList, error) {
	return []*metav1.APIResourceList{{GroupVersion: "v1"}}, &discovery.ErrGroupDiscoveryFailed{
		Groups: map[schema.GroupVersion]error{{Group: "broken.example.dev", Version: "v1"}: errors.New("unavailable")},
	}
}

// TestDownRefusesAPartialSweep: with no parent, Down sweeps; when
// discovery is incomplete, that is an error, never "nothing there".
func TestDownRefusesAPartialSweep(t *testing.T) {
	target := &apply.Target{
		Dynamic: dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
			map[schema.GroupVersionResource]string{{Version: "v1", Resource: "namespaces"}: "NamespaceList"}),
		Discovery: brokenDiscovery{},
	}
	_, err := apply.Down(
		t.Context(),
		identity.Default(),
		identity.Env{Name: "demo"},
		apply.Targets{Workload: target},
		apply.DownOptions{},
	)
	se := asA[*apply.ScanError](t, err)
	if !discovery.IsGroupDiscoveryFailedError(se.Err) {
		t.Errorf("scan error = %v", se)
	}
}
