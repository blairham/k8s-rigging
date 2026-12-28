// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package image

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/portforward"
	"k8s.io/client-go/transport/spdy"

	"github.com/blairham/k8s-rigging/capability"
)

// The in-cluster registry's names and port.
const (
	InClusterName  = "registry"
	InClusterPort  = 5000
	InClusterImage = "registry:2.8.3"
)

// InCluster is a registry run inside the cluster, for a cluster with no
// registry of its own that this machine can push to and its nodes pull
// from, such as a remote one. It is a registry Deployment and a NodePort
// Service in Namespace: images are pushed through a port-forward to it,
// and nodes pull them from localhost at the Service's node port, which
// container runtimes accept over plain HTTP. That needs kube-proxy to
// serve node ports on localhost, as its iptables mode does by default.
//
// Its storage is the pod's own: images are lost when the pod restarts and
// are built again on the next Up. Removing Namespace removes it.
type InCluster struct {
	Kube   kubernetes.Interface
	Config *rest.Config
	// Labels mark what it creates as the caller's.
	Labels map[string]string
	// Namespace is where it runs. Required.
	Namespace string
	// Image is the registry's image; empty means [InClusterImage].
	Image string
	// Poll is how often it checks for the registry's pod; zero means a
	// second.
	Poll time.Duration
}

// Start makes sure the registry runs, forwards a local port to it, and
// returns the registry to push to and pull from, and a function that ends
// the port-forward. The registry itself keeps running.
func (r InCluster) Start(ctx context.Context) (capability.Registry, func(), error) {
	pod, nodePort, err := r.Ensure(ctx)
	if err != nil {
		return capability.Registry{}, nil, err
	}
	local, stop, err := r.forward(ctx, pod)
	if err != nil {
		return capability.Registry{}, nil, err
	}
	return capability.Registry{
		Push: "localhost:" + strconv.Itoa(local),
		Pull: "localhost:" + strconv.Itoa(int(nodePort)),
	}, stop, nil
}

// Ensure creates the registry's namespace, Deployment and Service where
// they are missing, and waits for a ready pod. It returns the pod's name
// and the Service's node port.
func (r InCluster) Ensure(ctx context.Context) (pod string, nodePort int32, err error) {
	if r.Namespace == "" {
		return "", 0, Error("image: the in-cluster registry has no namespace")
	}
	sel := map[string]string{"app.kubernetes.io/name": InClusterName}
	lbl := map[string]string{}
	for k, v := range r.Labels {
		lbl[k] = v
	}
	for k, v := range sel {
		lbl[k] = v
	}
	meta := metav1.ObjectMeta{Name: InClusterName, Namespace: r.Namespace, Labels: lbl}
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: r.Namespace, Labels: r.Labels}}
	if _, err = r.Kube.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{}); err != nil &&
		!apierrors.IsAlreadyExists(err) {
		return "", 0, fmt.Errorf("image: creating the registry's namespace: %w", err)
	}
	one := int32(1)
	dep := &appsv1.Deployment{
		ObjectMeta: meta,
		Spec: appsv1.DeploymentSpec{
			Replicas: &one,
			Selector: &metav1.LabelSelector{MatchLabels: sel},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: lbl},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{
						Name:  InClusterName,
						Image: cmpOr(r.Image, InClusterImage),
						Ports: []corev1.ContainerPort{{ContainerPort: InClusterPort}},
						ReadinessProbe: &corev1.Probe{ProbeHandler: corev1.ProbeHandler{
							HTTPGet: &corev1.HTTPGetAction{Path: "/v2/", Port: intstr.FromInt32(InClusterPort)},
						}},
						VolumeMounts: []corev1.VolumeMount{{Name: "data", MountPath: "/var/lib/registry"}},
					}},
					Volumes: []corev1.Volume{{
						Name: "data", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}},
					}},
				},
			},
		},
	}
	if _, err = r.Kube.AppsV1().Deployments(r.Namespace).Create(ctx, dep, metav1.CreateOptions{}); err != nil &&
		!apierrors.IsAlreadyExists(err) {
		return "", 0, fmt.Errorf("image: creating the registry: %w", err)
	}
	svc := &corev1.Service{
		ObjectMeta: meta,
		Spec: corev1.ServiceSpec{
			Type:     corev1.ServiceTypeNodePort,
			Selector: sel,
			Ports:    []corev1.ServicePort{{Port: InClusterPort, TargetPort: intstr.FromInt32(InClusterPort)}},
		},
	}
	if _, err = r.Kube.CoreV1().Services(r.Namespace).Create(ctx, svc, metav1.CreateOptions{}); err != nil &&
		!apierrors.IsAlreadyExists(err) {
		return "", 0, fmt.Errorf("image: creating the registry's Service: %w", err)
	}
	got, err := r.Kube.CoreV1().Services(r.Namespace).Get(ctx, InClusterName, metav1.GetOptions{})
	if err != nil {
		return "", 0, fmt.Errorf("image: reading the registry's Service: %w", err)
	}
	if len(got.Spec.Ports) == 0 || got.Spec.Ports[0].NodePort == 0 {
		return "", 0, Error("image: the registry's Service has no node port")
	}
	pod, err = r.readyPod(ctx, labels.SelectorFromSet(sel).String())
	return pod, got.Spec.Ports[0].NodePort, err
}

func (r InCluster) readyPod(ctx context.Context, selector string) (string, error) {
	poll := r.Poll
	if poll == 0 {
		poll = time.Second
	}
	t := time.NewTicker(poll)
	defer t.Stop()
	for {
		pods, err := r.Kube.CoreV1().Pods(r.Namespace).List(ctx, metav1.ListOptions{LabelSelector: selector})
		if err != nil {
			return "", fmt.Errorf("image: listing the registry's pods: %w", err)
		}
		for _, p := range pods.Items {
			if p.DeletionTimestamp == nil && ready(p) {
				return p.Name, nil
			}
		}
		select {
		case <-ctx.Done():
			return "", fmt.Errorf("image: waiting for the registry to be ready: %w", ctx.Err())
		case <-t.C:
		}
	}
}

func ready(p corev1.Pod) bool {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

// forward forwards a free local port to the registry's pod.
func (r InCluster) forward(ctx context.Context, pod string) (int, func(), error) {
	if r.Config == nil {
		return 0, nil, Error("image: the in-cluster registry has no client config")
	}
	rt, upgrader, err := spdy.RoundTripperFor(r.Config)
	if err != nil {
		return 0, nil, err
	}
	u, err := url.Parse(r.Kube.CoreV1().RESTClient().Post().
		Resource("pods").Namespace(r.Namespace).Name(pod).SubResource("portforward").URL().String())
	if err != nil {
		return 0, nil, err
	}
	dialer := spdy.NewDialer(upgrader, &http.Client{Transport: rt}, http.MethodPost, u)
	stopCh, readyCh := make(chan struct{}), make(chan struct{})
	fw, err := portforward.NewOnAddresses(dialer, []string{"127.0.0.1"},
		[]string{"0:" + strconv.Itoa(InClusterPort)}, stopCh, readyCh, io.Discard, io.Discard)
	if err != nil {
		return 0, nil, err
	}
	errCh := make(chan error, 1)
	go func() { errCh <- fw.ForwardPorts() }()
	stop := func() { close(stopCh) }
	select {
	case <-readyCh:
	case ferr := <-errCh:
		return 0, nil, fmt.Errorf(
			"image: forwarding to the registry: %w",
			errors.Join(ferr, Error("ended before it was ready")),
		)
	case <-ctx.Done():
		stop()
		return 0, nil, ctx.Err()
	}
	ports, err := fw.GetPorts()
	if err != nil || len(ports) == 0 {
		stop()
		return 0, nil, fmt.Errorf("image: the forwarded port: %w", errors.Join(err, Error("none")))
	}
	return int(ports[0].Local), stop, nil
}
