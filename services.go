// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package rigging

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/blairham/stack-spec/engine"
	spec "github.com/blairham/stack-spec/stack"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/remotecommand"
	utilexec "k8s.io/client-go/util/exec"
	"k8s.io/streaming/pkg/httpstream"

	"github.com/blairham/k8s-rigging/cluster"
	"github.com/blairham/k8s-rigging/inspect"
)

// environment reads ref, and reports a missing or departing one as
// engine.ErrNotFound.
func (e *Engine) environment(ctx context.Context, c *cluster.Clients, ref engine.Ref) (*inspect.Environment, error) {
	env, err := inspect.Describe(ctx, c.Dynamic, e.opts.Identity, envOf(ref))
	switch {
	case errors.Is(err, inspect.ErrNotFound):
		return nil, fmt.Errorf("environment %q: %w", ref.Name, engine.ErrNotFound)
	case err != nil:
		return nil, err
	case env.Health == inspect.Terminating:
		return nil, fmt.Errorf("environment %q is being removed: %w", ref.Name, engine.ErrNotFound)
	}
	return env, nil
}

func (e *Engine) service(
	ctx context.Context,
	sess engine.Session,
	ref engine.ServiceRef,
) (*cluster.Clients, *inspect.Environment, *inspect.Service, error) {
	c, err := cluster.Connect(ctx, sess)
	if err != nil {
		return nil, nil, nil, err
	}
	env, err := e.environment(ctx, c, ref.Env)
	if err != nil {
		return nil, nil, nil, err
	}
	i := slices.IndexFunc(
		env.Services,
		func(s inspect.Service) bool { return s.Name == ref.Service && s.Controller != "" },
	)
	if i < 0 {
		return nil, nil, nil, fmt.Errorf("service %q: %w", ref.Service, engine.ErrNotFound)
	}
	return c, env, &env.Services[i], nil
}

func stateOf(s inspect.State) engine.State {
	switch s {
	case inspect.StateReady:
		return engine.StateReady
	case inspect.StateComplete:
		return engine.StateComplete
	case inspect.StateFailed:
		return engine.StateFailed
	case inspect.StateRunning:
		return engine.StateRunning
	default:
		return engine.StatePending
	}
}

// Status reports each service's state.
func (e *Engine) Status(ctx context.Context, sess engine.Session, ref engine.Ref) (*engine.Status, error) {
	c, err := cluster.Connect(ctx, sess)
	if err != nil {
		return nil, err
	}
	env, err := e.environment(ctx, c, ref)
	if err != nil {
		return nil, err
	}
	st := &engine.Status{Ref: ref}
	for _, s := range env.Services {
		if s.Controller == "" {
			continue
		}
		st.Services = append(st.Services, engine.ServiceStatus{
			Name: s.Name, State: stateOf(s.State), Message: s.Message, Replicas: s.Replicas, Ready: s.Ready,
		})
	}
	return st, nil
}

// Describe lists what exists for each service, as "Kind/name".
func (e *Engine) Describe(ctx context.Context, sess engine.Session, ref engine.Ref) (*engine.Description, error) {
	c, err := cluster.Connect(ctx, sess)
	if err != nil {
		return nil, err
	}
	env, err := e.environment(ctx, c, ref)
	if err != nil {
		return nil, err
	}
	d := &engine.Description{Ref: ref}
	for _, s := range env.Services {
		d.Services = append(d.Services, engine.ServiceDescription{Name: s.Name, Objects: slices.Clone(s.Objects)})
	}
	return d, nil
}

// Endpoints are each service port's address inside the cluster.
func (e *Engine) Endpoints(ctx context.Context, sess engine.Session, ref engine.Ref) ([]engine.Endpoint, error) {
	c, err := cluster.Connect(ctx, sess)
	if err != nil {
		return nil, err
	}
	return e.endpoints(ctx, c, ref)
}

func (e *Engine) endpoints(ctx context.Context, c *cluster.Clients, ref engine.Ref) ([]engine.Endpoint, error) {
	env, err := e.environment(ctx, c, ref)
	if err != nil {
		return nil, err
	}
	var out []engine.Endpoint
	for _, s := range env.Services {
		for _, p := range s.Ports {
			proto := spec.TCP
			if p.Protocol == string(corev1.ProtocolUDP) {
				proto = spec.UDP
			}
			name := p.Name
			if strings.HasPrefix(name, string(proto)+"-") {
				name = "" // render's name for an unnamed port
			}
			out = append(out, engine.Endpoint{
				Service: s.Name,
				URL:     fmt.Sprintf("%s://%s.%s.svc:%d", proto, s.Name, env.Namespace, p.Port),
				Port:    spec.Port{Name: name, Protocol: proto, Container: p.Port},
			})
		}
	}
	slices.SortFunc(out, func(a, b engine.Endpoint) int {
		return cmp.Or(cmp.Compare(a.Service, b.Service), cmp.Compare(a.Port.Container, b.Port.Container))
	})
	return out, nil
}

// Ready reports whether a service is ready, or its Job complete.
func (e *Engine) Ready(ctx context.Context, sess engine.Session, ref engine.ServiceRef) (bool, error) {
	_, _, s, err := e.service(ctx, sess, ref)
	if err != nil {
		return false, err
	}
	return s.State == inspect.StateReady || s.State == inspect.StateComplete, nil
}

func controllerResource(controller string) (schema.GroupVersionResource, string, bool) {
	kind, name, _ := strings.Cut(controller, "/")
	switch kind {
	case "Deployment":
		return schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}, name, true
	case "StatefulSet":
		return schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "statefulsets"}, name, true
	default:
		return schema.GroupVersionResource{}, name, false
	}
}

func (e *Engine) patchController(
	ctx context.Context,
	sess engine.Session,
	ref engine.ServiceRef,
	patch map[string]any,
) error {
	c, env, s, err := e.service(ctx, sess, ref)
	if err != nil {
		return err
	}
	r, name, ok := controllerResource(s.Controller)
	if !ok {
		return ErrNotScalable
	}
	data, err := json.Marshal(patch)
	if err != nil {
		return err
	}
	_, err = c.Dynamic.Resource(r).
		Namespace(env.Namespace).
		Patch(ctx, name, types.MergePatchType, data, metav1.PatchOptions{
			FieldManager: e.opts.Identity.FieldManager() + "-operations",
		})
	return err
}

// Scale sets a service's replica count. The next Up sets it back to the
// stack's.
func (e *Engine) Scale(ctx context.Context, sess engine.Session, ref engine.ServiceRef, replicas int) error {
	if replicas < 0 {
		return fmt.Errorf("rigging: cannot scale to %d replicas", replicas)
	}
	return e.patchController(ctx, sess, ref, map[string]any{"spec": map[string]any{"replicas": replicas}})
}

// RestartedAtAnnotation is stamped on a pod template to restart its pods.
func (e *Engine) RestartedAtAnnotation() string { return e.opts.Identity.Domain + "/restarted-at" }

// Restart replaces every replica of a service, as a rollout.
func (e *Engine) Restart(ctx context.Context, sess engine.Session, ref engine.ServiceRef) error {
	now := e.opts.Clock.Now().UTC().Format(time.RFC3339Nano)
	return e.patchController(ctx, sess, ref, map[string]any{"spec": map[string]any{"template": map[string]any{
		"metadata": map[string]any{"annotations": map[string]any{e.RestartedAtAnnotation(): now}},
	}}})
}

// pods returns a service's pods sorted by name, or only the one replica
// selects.
func (e *Engine) pods(
	ctx context.Context,
	sess engine.Session,
	ref engine.ServiceRef,
	replica *int,
) (*cluster.Clients, string, []corev1.Pod, error) {
	c, env, s, err := e.service(ctx, sess, ref)
	if err != nil {
		return nil, "", nil, err
	}
	sel := labels.Merge(e.opts.Identity.Labels(envOf(ref.Env)), s.Selector)
	list, err := c.Kube.CoreV1().
		Pods(env.Namespace).
		List(ctx, metav1.ListOptions{LabelSelector: labels.SelectorFromSet(sel).String()})
	if err != nil {
		return nil, "", nil, err
	}
	pods := list.Items
	slices.SortFunc(pods, func(a, b corev1.Pod) int { return cmp.Compare(a.Name, b.Name) })
	if replica == nil {
		return c, env.Namespace, pods, nil
	}
	if *replica < 0 || *replica >= len(pods) {
		return nil, "", nil, fmt.Errorf("replica %d of service %q: %w", *replica, ref.Service, engine.ErrNotFound)
	}
	return c, env.Namespace, pods[*replica : *replica+1], nil
}

// Kill deletes replicas at once, as a crash would; their controller makes
// new ones.
func (e *Engine) Kill(ctx context.Context, sess engine.Session, ref engine.ServiceRef, opts engine.KillOptions) error {
	c, ns, pods, err := e.pods(ctx, sess, ref, opts.Replica)
	if err != nil {
		return err
	}
	zero := int64(0)
	var errs []error
	for _, p := range pods {
		uid := p.UID
		err := c.Kube.CoreV1().Pods(ns).Delete(ctx, p.Name, metav1.DeleteOptions{
			GracePeriodSeconds: &zero, Preconditions: &metav1.Preconditions{UID: &uid},
		})
		if err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// lockedWriter lets several log streams share one writer.
type lockedWriter struct {
	w  io.Writer
	mu sync.Mutex
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// Logs writes a service's logs to w: each replica in turn, or all at once
// when following.
func (e *Engine) Logs(
	ctx context.Context,
	sess engine.Session,
	ref engine.ServiceRef,
	opts engine.LogOptions,
	w io.Writer,
) error {
	c, ns, pods, err := e.pods(ctx, sess, ref, opts.Replica)
	if err != nil {
		return err
	}
	logOpts := &corev1.PodLogOptions{Container: ref.Service, Follow: opts.Follow}
	if opts.Tail > 0 {
		tail := int64(opts.Tail)
		logOpts.TailLines = &tail
	}
	stream := func(pod string, out io.Writer) error {
		rc, err := c.Kube.CoreV1().Pods(ns).GetLogs(pod, logOpts).Stream(ctx)
		if err != nil {
			return fmt.Errorf("logs of %s: %w", pod, err)
		}
		_, err = io.Copy(out, rc)
		return errors.Join(err, rc.Close())
	}
	if !opts.Follow || len(pods) < 2 {
		var errs []error
		for _, p := range pods {
			errs = append(errs, stream(p.Name, w))
		}
		return errors.Join(errs...)
	}
	lw := &lockedWriter{w: w}
	errs := make([]error, len(pods))
	var wg sync.WaitGroup
	for i, p := range pods {
		wg.Go(func() { errs[i] = stream(p.Name, lw) })
	}
	wg.Wait()
	return errors.Join(errs...)
}

func podReady(p corev1.Pod) bool {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

// Exec runs a command in one replica: the one asked for, or the first
// ready one.
func (e *Engine) Exec(
	ctx context.Context,
	sess engine.Session,
	ref engine.ServiceRef,
	req engine.ExecRequest,
) (*engine.ExecResult, error) {
	c, ns, pods, err := e.pods(ctx, sess, ref, req.Replica)
	if err != nil {
		return nil, err
	}
	if req.Replica == nil {
		pods = slices.DeleteFunc(pods, func(p corev1.Pod) bool { return !podReady(p) })
	}
	if len(pods) == 0 {
		return nil, fmt.Errorf("no ready replica of service %q: %w", ref.Service, engine.ErrNotFound)
	}
	u := c.Kube.CoreV1().RESTClient().Post().Resource("pods").Namespace(ns).Name(pods[0].Name).SubResource("exec").
		VersionedParams(&corev1.PodExecOptions{
			Container: ref.Service, Command: req.Command,
			Stdin: req.Stdin != nil, Stdout: req.Stdout != nil, Stderr: req.Stderr != nil,
		}, scheme.ParameterCodec).URL()
	ws, err := remotecommand.NewWebSocketExecutor(c.Config, "GET", u.String())
	if err != nil {
		return nil, err
	}
	spdy, err := remotecommand.NewSPDYExecutor(c.Config, "POST", u)
	if err != nil {
		return nil, err
	}
	exec, err := remotecommand.NewFallbackExecutor(ws, spdy, httpstream.IsUpgradeFailure)
	if err != nil {
		return nil, err
	}
	err = exec.StreamWithContext(
		ctx,
		remotecommand.StreamOptions{Stdin: req.Stdin, Stdout: req.Stdout, Stderr: req.Stderr},
	)
	var exit utilexec.ExitError
	if errors.As(err, &exit) {
		return &engine.ExecResult{ExitCode: exit.ExitStatus()}, nil
	}
	if err != nil {
		return nil, err
	}
	return &engine.ExecResult{}, nil
}
