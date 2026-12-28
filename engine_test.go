// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package rigging_test

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/blairham/stack-spec/backends"
	"github.com/blairham/stack-spec/conformance"
	"github.com/blairham/stack-spec/engine"
	spec "github.com/blairham/stack-spec/stack"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	rigging "github.com/blairham/k8s-rigging"
	"github.com/blairham/k8s-rigging/cluster"
	"github.com/blairham/k8s-rigging/inspect"
	"github.com/blairham/k8s-rigging/internal/kubetest"
)

var server *kubetest.Server

func TestMain(m *testing.M) {
	os.Exit(kubetest.Main(m, os.Getenv("KUBEBUILDER_ASSETS"), os.Getenv("RIGGING_REQUIRE_ENVTEST") != "", os.Stderr,
		func(s *kubetest.Server) { server = s }))
}

const fast = 20 * time.Millisecond

// session connects to the envtest server through the existing provider,
// with a stand-in controller running until the test ends.
func session(t *testing.T, fail func(string) bool) (*cluster.Session, *cluster.Clients) {
	t.Helper()
	if server == nil {
		t.Skip("KUBEBUILDER_ASSETS is not set: no envtest binaries")
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("KUBECONFIG", t.TempDir()+"/none")
	kc, err := server.Kubeconfig("envtest")
	if err != nil {
		t.Fatal(err)
	}
	sess := cluster.FromProvider(kubetest.Session(t, kc))
	c, err := cluster.Connect(t.Context(), sess)
	if err != nil {
		t.Fatal(err)
	}
	kubetest.Controller(t, c.Dynamic, "", kubetest.ControllerOptions{FailJob: fail, FinalizeNamespaces: true})
	return sess, c
}

func newEngine(t *testing.T) *rigging.Engine {
	t.Helper()
	e, err := rigging.New(rigging.Options{Poll: fast})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// TestConformance runs stack-spec's engine suite on the envtest tier.
// There are no pods there, so kill and logs act on none, and exec is left
// out; a cluster with nodes covers those.
func TestConformance(t *testing.T) {
	sess, _ := session(t, nil)
	conformance.Engine(t, conformance.EngineHarness{
		Driver:  rigging.Driver(rigging.Options{Poll: fast}),
		Session: func(context.Context) (engine.Session, error) { return sess, nil },
		Service: conformance.Service{Image: "example.dev/echo:1", Port: 8080},
		Timeout: 30 * time.Second,
		Poll:    fast,
	})
}

func TestEntryConformance(t *testing.T) {
	conformance.Entry(t, backends.KindEngine, rigging.Entry())
}

func load(t *testing.T, doc string) *spec.Stack {
	t.Helper()
	s, err := spec.Decode("stack.yaml", []byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

const shop = `name: shop
kubernetes:
  secrets:
    token: {generate: {length: 16}}
services:
  migrate:
    image: example.dev/migrate:1
    kubernetes: {kind: Job}
  web:
    image: example.dev/web:1
    ports: [{container: 3000, name: http}, {container: 9090}]
    secrets: {TOKEN: {ref: token}}
    dependsOn: {migrate: {condition: completed}}
`

func TestPlanCreatesNothing(t *testing.T) {
	sess, c := session(t, nil)
	e := newEngine(t)
	p, err := e.Plan(t.Context(), load(t, shop), sess, engine.Ref{Name: "planned"})
	if err != nil {
		t.Fatal(err)
	}
	if p.Render.ClusterID() != sess.Cluster().ID || p.Render.Namespace() != "rigging-planned" {
		t.Errorf("plan header = %q %q", p.Render.ClusterID(), p.Render.Namespace())
	}
	if _, err := c.Kube.CoreV1().
		Namespaces().
		Get(t.Context(), "rigging-planned", metav1.GetOptions{}); !apierrors.IsNotFound(
		err,
	) {
		t.Errorf("Plan created the namespace: %v", err)
	}
	if _, err := e.Status(t.Context(), sess, engine.Ref{Name: "planned"}); !errors.Is(err, engine.ErrNotFound) {
		t.Errorf("Status after Plan = %v, want not found", err)
	}
}

func TestUpStatusEndpointsList(t *testing.T) {
	var failing atomic.Bool
	sess, c := session(t, func(string) bool { return failing.Load() })
	e := newEngine(t)
	ref := engine.Ref{Name: "shop", Owner: "alice"}
	env, err := e.Up(t.Context(), load(t, shop), sess, ref, engine.UpOptions{})
	if err != nil {
		t.Fatal(err)
	}
	urls := make([]string, 0, len(env.Endpoints))
	for _, ep := range env.Endpoints {
		urls = append(urls, ep.Service+" "+ep.Port.Name+" "+ep.URL)
	}
	want := []string{
		"web http tcp://web.rigging-shop-alice.svc:3000",
		"web  tcp://web.rigging-shop-alice.svc:9090",
	}
	if !slices.Equal(urls, want) {
		t.Errorf("endpoints = %q", urls)
	}
	st, err := e.Status(t.Context(), sess, ref)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(st.Services))
	for _, s := range st.Services {
		got = append(got, s.Name+" "+string(s.State))
	}
	if !slices.Equal(got, []string{"migrate completed", "web ready"}) {
		t.Errorf("status = %v", got)
	}
	err = e.Scale(t.Context(), sess, engine.ServiceRef{Env: ref, Service: "migrate"}, 2)
	if !errors.Is(err, rigging.ErrNotScalable) {
		t.Errorf("scaling a Job = %v", err)
	}
	err = e.Down(t.Context(), sess, ref, engine.DownOptions{KeepVolumes: true})
	if !errors.Is(err, rigging.ErrKeepVolumes) {
		t.Errorf("Down keeping volumes = %v", err)
	}

	// A second environment whose Job fails: Up says so, and List tells the
	// two apart.
	failing.Store(true)
	bad := engine.Ref{Name: "broken"}
	_, err = e.Up(t.Context(), load(t, shop), sess, bad, engine.UpOptions{})
	if err == nil || !strings.Contains(err.Error(), "BackoffLimitExceeded") {
		t.Fatalf("Up with a failing Job = %v", err)
	}
	envs, err := e.List(t.Context(), sess, inspect.Options{})
	if err != nil {
		t.Fatal(err)
	}
	health := map[string]inspect.Health{}
	for _, x := range envs {
		health[x.Namespace] = x.Health
	}
	if health["rigging-shop-alice"] != inspect.Healthy || health["rigging-broken"] != inspect.Degraded {
		t.Errorf("health = %v", health)
	}
	if _, cerr := c.Kube.CoreV1().Namespaces().Create(t.Context(), residue(), metav1.CreateOptions{}); cerr != nil {
		t.Fatal(cerr)
	}
	envs, err = e.List(
		t.Context(),
		sess,
		inspect.Options{Foreign: func(l map[string]string) bool { return l["rigging.io/environment"] == "left" }},
	)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(envs, func(x inspect.Environment) bool { return x.Namespace == "rigging-left" })
	if i < 0 || envs[i].Health != inspect.Residue || !envs[i].Foreign {
		t.Errorf("residue = %+v", envs)
	}
	removed := &sink{}
	if err := e.Down(t.Context(), sess, ref, engine.DownOptions{Events: removed}); err != nil {
		t.Fatal(err)
	}
	pruned := false
	for _, ev := range removed.events {
		pruned = pruned || strings.HasPrefix(ev.Message, "pruned ")
		if ev.Phase != engine.PhaseRemove && ev.Phase != engine.PhaseDone {
			t.Errorf("Down event %q is in phase %q, want %q", ev.Message, ev.Phase, engine.PhaseRemove)
		}
	}
	if !pruned {
		t.Errorf("Down pruned nothing: %v", removed.events)
	}
	for _, r := range []engine.Ref{bad, {Name: "left"}} {
		if err := e.Down(t.Context(), sess, r, engine.DownOptions{}); err != nil {
			t.Fatal(err)
		}
	}
}

func residue() *corev1.Namespace {
	return &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "rigging-left", Labels: map[string]string{
		"app.kubernetes.io/managed-by": "rigging", "rigging.io/environment": "left",
	}, Annotations: map[string]string{"rigging.io/owned": "true"}}}
}

func TestCheckRefusesBadKubernetesBlock(t *testing.T) {
	e := newEngine(t)
	s := load(t, "name: shop\nkubernetes:\n  isolation: sometimes\nservices:\n  web:\n    image: example.dev/web:1\n")
	err := e.Check(t.Context(), s, nil)
	var ce *engine.CheckError
	var ve *spec.ValidationError
	if !errors.As(err, &ce) || !errors.As(err, &ve) || !strings.Contains(err.Error(), "isolation") {
		t.Errorf("Check = %v, want a CheckError carrying the located problem", err)
	}
	if err := e.Check(t.Context(), load(t, shop), nil); err != nil {
		t.Errorf("Check of a good stack = %v", err)
	}
}

// TestCheckIndentsEveryProblem: several problems in the kubernetes blocks
// each get their own indented line under the check error's heading.
func TestCheckIndentsEveryProblem(t *testing.T) {
	e := newEngine(t)
	s := load(t, "name: shop\nkubernetes:\n  isolation: sometimes\nservices:\n  db:\n"+
		"    image: example.dev/db:1\n    kubernetes: {storage: {size: 1Gi}}\n")
	err := e.Check(t.Context(), s, nil)
	if err == nil {
		t.Fatal("Check accepted two bad kubernetes blocks")
	}
	lines := strings.Split(err.Error(), "\n")
	if len(lines) != 3 {
		t.Fatalf("Check = %q, want a heading and two problems", err)
	}
	for _, l := range lines[1:] {
		if !strings.HasPrefix(l, "  stack.yaml:") {
			t.Errorf("problem line %q is not indented", l)
		}
	}
	var ve *spec.ValidationError
	if !errors.As(err, &ve) {
		t.Error("the problems are no longer validation errors")
	}
}

// sink records the events it is sent.
type sink struct {
	events []engine.Event
}

func (s *sink) Event(e engine.Event) { s.events = append(s.events, e) }

type dockerOnlySession struct{}

func (dockerOnlySession) Cluster() engine.Cluster {
	return engine.Cluster{Provider: "docker", Name: "default"}
}

func (dockerOnlySession) Kubeconfig(context.Context) ([]byte, error) {
	return nil, engine.ErrNotKubernetes
}
func (dockerOnlySession) Kind() engine.SessionKind { return engine.SessionDocker }
func (dockerOnlySession) Docker(context.Context) (engine.DockerEndpoint, error) {
	return engine.DockerEndpoint{Host: "unix:///var/run/docker.sock"}, nil
}

// TestCheckRefusesADockerSession: the engine runs on Kubernetes only, and
// says so before looking at the stack.
func TestCheckRefusesADockerSession(t *testing.T) {
	var sk *engine.SessionKindError
	if err := newEngine(t).Check(t.Context(), load(t, shop), dockerOnlySession{}); !errors.As(err, &sk) {
		t.Errorf("Check on a docker session = %v, want a *engine.SessionKindError", err)
	}
}
