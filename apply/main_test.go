// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package apply_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	"github.com/blairham/k8s-rigging/apply"
	"github.com/blairham/k8s-rigging/capability"
	"github.com/blairham/k8s-rigging/identity"
	"github.com/blairham/k8s-rigging/internal/kubetest"
	"github.com/blairham/k8s-rigging/render"
	"github.com/blairham/k8s-rigging/secret"
	"github.com/blairham/k8s-rigging/stack"
)

// server is the envtest API server, nil when its binaries are absent.
var server *kubetest.Server

// TestMain starts one API server for the package's envtest tier, from the
// binaries KUBEBUILDER_ASSETS names. Without them, those tests skip; with
// RIGGING_REQUIRE_ENVTEST set, as CI sets it, their absence fails the run.
func TestMain(m *testing.M) { os.Exit(runTests(m)) }

func runTests(m *testing.M) int {
	assets := os.Getenv("KUBEBUILDER_ASSETS")
	if assets == "" {
		if os.Getenv("RIGGING_REQUIRE_ENVTEST") != "" {
			fmt.Fprintln(os.Stderr, "RIGGING_REQUIRE_ENVTEST is set and KUBEBUILDER_ASSETS is not")
			return 1
		}
		return m.Run()
	}
	dir, err := os.MkdirTemp("", "kubetest-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer os.RemoveAll(dir) //nolint:errcheck // best effort
	srv, err := kubetest.Start(context.Background(), assets, dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer srv.Stop() //nolint:errcheck // the process is ending
	server = srv
	return m.Run()
}

// cluster is one test's view of the envtest server.
type cluster struct {
	t      *testing.T
	target *apply.Target
	dyn    dynamic.Interface
	cs     kubernetes.Interface
}

func envtest(t *testing.T) *cluster {
	t.Helper()
	if server == nil {
		t.Skip("KUBEBUILDER_ASSETS is not set: no envtest binaries")
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("KUBECONFIG", t.TempDir()+"/none")
	target, err := apply.NewTarget(server.Config, "cluster-1")
	if err != nil {
		t.Fatal(err)
	}
	cs, err := kubernetes.NewForConfig(server.Config)
	if err != nil {
		t.Fatal(err)
	}
	return &cluster{t: t, target: target, dyn: target.Dynamic, cs: cs}
}

type noPorts struct{}

func (noPorts) HostPort(string, string) (int, bool) { return 0, false }

type clock struct{}

func (clock) Now() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) }

// build turns a stack document into a plan and its secrets for env.
func (c *cluster) build(
	doc string,
	env identity.Env,
	caps capability.Capabilities,
	exts ...render.Extension,
) (*render.Plan, []*corev1.Secret) {
	c.t.Helper()
	decoders := map[string]stack.ExtensionDecoder{}
	for _, e := range exts {
		decoders[e.Name()] = e
	}
	s, err := stack.Load(c.t.Context(), stack.LoadOptions{
		Root: fstest.MapFS{"stack.yaml": {Data: []byte(doc)}}, Extensions: decoders,
	})
	if err != nil {
		c.t.Fatal(err)
	}
	sp, err := stack.Resolve(s, stack.ResolveInput{Env: env, Capabilities: caps, Ports: noPorts{}})
	if err != nil {
		c.t.Fatal(err)
	}
	secrets, err := secret.Plan(c.t.Context(), sp, secret.Deps{
		Reader: secretReader{c.cs}, Clock: clock{}, Rand: rand.NewChaCha8([32]byte{1}),
	}, secret.Options{})
	if err != nil {
		c.t.Fatal(err)
	}
	p, err := render.Render(sp, render.Inputs{Secrets: secrets, ClusterID: "cluster-1", Extensions: exts})
	if err != nil {
		c.t.Fatal(err)
	}
	return p, secrets.Objects(sp.Identity, sp.Env)
}

type secretReader struct{ cs kubernetes.Interface }

func (r secretReader) Secret(ctx context.Context, ns, name string) (*corev1.Secret, error) {
	s, err := r.cs.CoreV1().Secrets(ns).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, nil //nolint:nilnil // secret.Reader's contract: nil means absent
	}
	return s, err
}

func gvr(group, resource string) schema.GroupVersionResource {
	return schema.GroupVersionResource{Group: group, Version: "v1", Resource: resource}
}

func deployments() schema.GroupVersionResource  { return gvr("apps", "deployments") }
func statefulSets() schema.GroupVersionResource { return gvr("apps", "statefulsets") }
func jobs() schema.GroupVersionResource         { return gvr("batch", "jobs") }
func services() schema.GroupVersionResource     { return gvr("", "services") }
func secrets() schema.GroupVersionResource      { return gvr("", "secrets") }
func configMaps() schema.GroupVersionResource   { return gvr("", "configmaps") }

// get returns the object, or nil when it does not exist.
func (c *cluster) get(r schema.GroupVersionResource, ns, name string) *unstructured.Unstructured {
	c.t.Helper()
	o, err := c.dyn.Resource(r).Namespace(ns).Get(c.t.Context(), name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		c.t.Fatal(err)
	}
	return o
}

// controller stands in for the controllers envtest does not run: it marks
// workloads in namespace ns rolled out and Jobs complete, or failed when
// fail says so. It is driven by watch events, not by time.
func (c *cluster) controller(ns string, fail func(job string) bool) {
	c.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{}, 3)
	c.t.Cleanup(func() {
		cancel()
		for range 3 {
			<-done
		}
	})
	for _, r := range []schema.GroupVersionResource{deployments(), statefulSets(), jobs()} {
		w, err := c.dyn.Resource(r).Namespace(ns).Watch(ctx, metav1.ListOptions{})
		if err != nil {
			c.t.Fatal(err)
		}
		go func() {
			defer func() { done <- struct{}{} }()
			defer w.Stop()
			for ev := range w.ResultChan() {
				o, ok := ev.Object.(*unstructured.Unstructured)
				if !ok || (ev.Type != watch.Added && ev.Type != watch.Modified) {
					continue
				}
				if status(o, fail) {
					// A conflict means a newer version is on its way as another event.
					_, _ = c.dyn.Resource(r).Namespace(ns).UpdateStatus(ctx, o, metav1.UpdateOptions{}) //nolint:errcheck // see above
				}
			}
		}()
	}
}

// status fills in what the controller would, and reports whether anything
// changed.
func status(o *unstructured.Unstructured, fail func(string) bool) bool {
	if o.GetKind() == "Job" {
		if _, found, _ := unstructured.NestedSlice(
			o.Object,
			"status",
			"conditions",
		); found { //nolint:errcheck // absent is none
			return false
		}
		now := metav1.Now().UTC().Format(time.RFC3339)
		st := map[string]any{"startTime": now}
		if fail != nil && fail(o.GetName()) {
			st["failed"] = int64(1)
			st["conditions"] = []any{
				cond("FailureTarget", "BackoffLimitExceeded", now),
				cond("Failed", "BackoffLimitExceeded", now),
			}
		} else {
			st["succeeded"] = int64(1)
			st["completionTime"] = now
			st["conditions"] = []any{
				cond("SuccessCriteriaMet", "CompletionsReached", now),
				cond("Complete", "CompletionsReached", now),
			}
		}
		o.Object["status"] = st
		return true
	}
	gen := o.GetGeneration()
	if og, _, _ := unstructured.NestedInt64(
		o.Object,
		"status",
		"observedGeneration",
	); og >= gen { //nolint:errcheck // absent is zero
		return false
	}
	n, found, _ := unstructured.NestedInt64(o.Object, "spec", "replicas") //nolint:errcheck // absent is one
	if !found {
		n = 1
	}
	st := map[string]any{"observedGeneration": gen, "replicas": n, "updatedReplicas": n, "readyReplicas": n}
	if o.GetKind() == "Deployment" {
		st["availableReplicas"] = n
	} else {
		st["currentReplicas"] = n
		st["availableReplicas"] = n
	}
	o.Object["status"] = st
	return true
}

func cond(typ, reason, now string) map[string]any {
	return map[string]any{
		"type":               typ,
		"status":             "True",
		"reason":             reason,
		"message":            strings.ToLower(reason),
		"lastTransitionTime": now,
		"lastProbeTime":      now,
	}
}

// events records apply's events.
type events struct{ list []apply.Event }

func (e *events) add(ev apply.Event) { e.list = append(e.list, ev) }

func (e *events) has(typ apply.EventType, kind, name string) bool {
	for _, ev := range e.list {
		if ev.Type == typ && ev.Object.Kind == kind && ev.Object.Name == name {
			return true
		}
	}
	return false
}

func refs(rs []apply.Ref) []string {
	out := make([]string, 0, len(rs))
	for _, r := range rs {
		out = append(out, r.String())
	}
	return out
}

func asA[T error](t *testing.T, err error) T {
	t.Helper()
	var target T
	if !errors.As(err, &target) {
		t.Fatalf("got %v, want a %T", err, target)
	}
	return target
}
