// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package image_test

import (
	"context"
	"errors"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/blairham/k8s-rigging/image"
)

// withNodePorts gives each Service created a node port, as the API server
// would.
func withNodePorts(c *fake.Clientset) *fake.Clientset {
	c.PrependReactor("create", "services", func(a k8stesting.Action) (bool, runtime.Object, error) {
		create, ok := a.(k8stesting.CreateAction)
		if !ok {
			return false, nil, nil
		}
		svc, ok := create.GetObject().(*corev1.Service)
		if !ok {
			return false, nil, nil
		}
		for i := range svc.Spec.Ports {
			svc.Spec.Ports[i].NodePort = 30500
		}
		return false, nil, nil
	})
	return c
}

func registryPod(ready corev1.ConditionStatus) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: "registry-1", Namespace: "rigging-registry",
			Labels: map[string]string{"app.kubernetes.io/name": "registry"},
		},
		Status: corev1.PodStatus{Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: ready}}},
	}
}

func TestInClusterEnsure(t *testing.T) {
	kube := withNodePorts(fake.NewClientset(registryPod(corev1.ConditionTrue)))
	r := image.InCluster{Kube: kube, Namespace: "rigging-registry", Labels: map[string]string{"rigging.io/owned": "true"}}
	for range 2 { // the second finds everything made
		pod, port, err := r.Ensure(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if pod != "registry-1" || port != 30500 {
			t.Errorf("Ensure = %q, %d", pod, port)
		}
	}
	dep, err := kube.AppsV1().Deployments("rigging-registry").Get(t.Context(), "registry", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	c := dep.Spec.Template.Spec.Containers[0]
	if c.Image != image.InClusterImage || dep.Labels["rigging.io/owned"] != "true" || c.ReadinessProbe == nil {
		t.Errorf("Deployment = %+v", dep)
	}
	ns, err := kube.CoreV1().Namespaces().Get(t.Context(), "rigging-registry", metav1.GetOptions{})
	if err != nil || ns.Labels["rigging.io/owned"] != "true" {
		t.Errorf("namespace = %+v, %v", ns, err)
	}
	svc, err := kube.CoreV1().Services("rigging-registry").Get(t.Context(), "registry", metav1.GetOptions{})
	if err != nil || svc.Spec.Type != corev1.ServiceTypeNodePort {
		t.Errorf("Service = %+v, %v", svc, err)
	}
}

func TestInClusterWaitsForReady(t *testing.T) {
	kube := withNodePorts(fake.NewClientset(registryPod(corev1.ConditionFalse)))
	ctx, cancel := context.WithCancel(t.Context())
	lists := 0
	kube.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		if lists++; lists == 2 {
			cancel() // seen not ready twice: give up rather than wait
		}
		return false, nil, nil
	})
	r := image.InCluster{Kube: kube, Namespace: "rigging-registry", Poll: time.Millisecond}
	if _, _, err := r.Ensure(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("a registry never ready: %v", err)
	}
	if _, _, err := (image.InCluster{Kube: kube}).Ensure(t.Context()); err == nil {
		t.Error("no namespace was accepted")
	}
}
