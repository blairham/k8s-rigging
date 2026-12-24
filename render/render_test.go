// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package render_test

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/cryptotest"
	"testing/fstest"
	"time"

	spec "github.com/blairham/stack-spec/stack"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/blairham/k8s-rigging/capability"
	"github.com/blairham/k8s-rigging/identity"
	"github.com/blairham/k8s-rigging/render"
	"github.com/blairham/k8s-rigging/secret"
	"github.com/blairham/k8s-rigging/stack"
)

var update = flag.Bool("update", false, "rewrite golden files")

// exposure is a test extension. For each exposed host it binds the host on
// the host cluster (a ConfigMap in the namespace its settings name), and it
// adds a PodDisruptionBudget to the web service's own unit.
type exposure struct{}

type exposureSettings struct {
	HostNamespace string `yaml:"hostNamespace"`
}

func (exposure) Name() string     { return "exposure" }
func (exposure) NewSettings() any { return &exposureSettings{} }

func (exposure) Contribute(s *stack.Spec, settings any) ([]render.Contribution, error) {
	set, ok := settings.(*exposureSettings)
	if !ok || set.HostNamespace == "" {
		return nil, errors.New("exposure needs hostNamespace")
	}
	var bindings []*unstructured.Unstructured
	for _, name := range []string{"api", "web"} {
		for _, e := range s.Services[name].Expose {
			cm := &unstructured.Unstructured{}
			cm.SetAPIVersion("v1")
			cm.SetKind("ConfigMap")
			cm.SetName(s.Namespace + "-" + name)
			cm.SetNamespace(set.HostNamespace)
			_ = unstructured.SetNestedField(cm.Object, e.Host+e.Path, "data", "route")
			bindings = append(bindings, cm)
		}
	}
	pdb := &unstructured.Unstructured{}
	pdb.SetAPIVersion("policy/v1")
	pdb.SetKind("PodDisruptionBudget")
	pdb.SetName("web")
	pdb.SetNamespace(s.Namespace)
	_ = unstructured.SetNestedField(pdb.Object, int64(1), "spec", "minAvailable")
	return []render.Contribution{
		{Name: "bindings", Scope: identity.ScopeHost, Objects: bindings},
		{Service: "web", Scope: identity.ScopeWorkload, Objects: []*unstructured.Unstructured{pdb}},
	}, nil
}

type cluster map[string]*corev1.Secret

func (c cluster) Secret(_ context.Context, _, name string) (*corev1.Secret, error) {
	return c[name], nil
}

type clock struct{}

func (clock) Now() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) }

type noPorts struct{}

func (noPorts) HostPort(string, string) (int, bool) { return 15432, true }

func existing() cluster {
	return cluster{
		"shared-upstream": {
			ObjectMeta: metav1.ObjectMeta{Name: "shared-upstream"},
			Data:       map[string][]byte{"url": []byte("u")},
		},
		"blog-keys": {ObjectMeta: metav1.ObjectMeta{Name: "blog-keys"}, Data: map[string][]byte{
			"api": []byte("k"), "cert": []byte("c"),
		}},
	}
}

type fixture struct {
	dir  string
	exts []render.Extension
	caps capability.Capabilities
}

func fixtures() map[string]fixture {
	return map[string]fixture{
		"layered": {
			dir: "testdata/layered",
			caps: capability.Capabilities{
				IngressClass: "nginx", Layered: true,
				NodeGroups: []capability.NodeGroup{{Name: "general", Labels: map[string]string{"pool": "general"}}},
			},
			exts: []render.Extension{exposure{}},
		},
		"plain": {
			dir: "testdata/plain",
			caps: capability.Capabilities{NodeGroups: []capability.NodeGroup{{
				Name: "gpu", Labels: map[string]string{"pool": "gpu"}, Taints: []string{"gpu=true:NoSchedule", "spot:NoExecute"},
			}}},
		},
	}
}

// build loads, resolves, plans secrets for and renders a fixture, with
// fixed randomness and time so the plan is byte-stable.
func build(t *testing.T, f fixture) (*stack.Spec, *secret.Set, *render.Plan, error) {
	t.Helper()
	cryptotest.SetGlobalRandom(t, 7)
	decoders := map[string]stack.ExtensionDecoder{}
	for _, e := range f.exts {
		decoders[e.Name()] = e
	}
	s, err := stack.Load(t.Context(), stack.LoadOptions{Root: os.DirFS(f.dir), Extensions: decoders})
	if err != nil {
		t.Fatal(err)
	}
	sp, err := stack.Resolve(
		s,
		stack.ResolveInput{Env: identity.Env{Name: "demo", Owner: "alice"}, Capabilities: f.caps, Ports: noPorts{}},
	)
	if err != nil {
		t.Fatal(err)
	}
	secrets, err := secret.Plan(t.Context(), sp, secret.Deps{
		Reader: existing(), Clock: clock{}, Rand: rand.NewChaCha8([32]byte{7}),
		Env: func(string) (string, bool) { return "from-the-caller", true },
	}, secret.Options{})
	if err != nil {
		t.Fatal(err)
	}
	p, err := render.Render(sp, render.Inputs{
		Secrets: secrets, ClusterID: "cluster-1234", Extensions: f.exts,
		Images: map[string]string{"api": "registry.example.dev/shop/api:0123abcd"},
	})
	return sp, secrets, p, err
}

// TestRenderGolden renders each fixture and compares the plan's stable
// form with a golden file.
func TestRenderGolden(t *testing.T) {
	for name, f := range fixtures() {
		t.Run(name, func(t *testing.T) {
			_, _, p, err := build(t, f)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(p)
			if err != nil {
				t.Fatal(err)
			}
			var v any
			if uerr := json.Unmarshal(raw, &v); uerr != nil {
				t.Fatal(err)
			}
			got, err := json.MarshalIndent(v, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, '\n')
			golden := filepath.Join(f.dir, "plan.golden.json")
			if *update {
				if werr := os.WriteFile(golden, got, 0o600); werr != nil {
					t.Fatal(werr)
				}
			}
			want, err := os.ReadFile(golden)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != string(want) {
				t.Errorf("the plan differs from %s; rerun with -update and review the diff", golden)
			}
		})
	}
}

func TestRenderIsPure(t *testing.T) {
	f := fixtures()["layered"]
	sp, secrets, p, err := build(t, f)
	if err != nil {
		t.Fatal(err)
	}
	before, err := json.Marshal(sp.Services)
	if err != nil {
		t.Fatal(err)
	}
	q, err := render.Render(sp, render.Inputs{
		Secrets: secrets, ClusterID: "cluster-1234", Extensions: f.exts,
		Images: map[string]string{"api": "registry.example.dev/shop/api:0123abcd"},
	})
	if err != nil {
		t.Fatal(err)
	}
	a, _ := json.Marshal(p)
	b, _ := json.Marshal(q)
	if string(a) != string(b) {
		t.Error("two renders of the same inputs differ")
	}
	after, _ := json.Marshal(sp.Services)
	if string(before) != string(after) {
		t.Error("Render changed the spec")
	}

	// Changing an object Units hands out does not change the plan.
	u := p.Units(identity.ScopeWorkload)[0]
	u.Objects()[0].SetName("changed")
	if p.Units(identity.ScopeWorkload)[0].Objects()[0].GetName() == "changed" {
		t.Error("Units handed out the plan's own objects")
	}
}

func TestPlanShape(t *testing.T) {
	_, _, p, err := build(t, fixtures()["layered"])
	if err != nil {
		t.Fatal(err)
	}
	if p.ClusterID() != "cluster-1234" || p.Namespace() != "rigging-demo-alice" || !p.Layered() {
		t.Errorf("plan header = %q %q %v", p.ClusterID(), p.Namespace(), p.Layered())
	}
	work := p.Units(identity.ScopeWorkload)
	got := make([]string, 0, len(work))
	for _, u := range work {
		objs := u.Objects()
		kinds := make([]string, 0, len(objs))
		for _, o := range objs {
			kinds = append(kinds, o.GetKind())
		}
		got = append(
			got,
			fmt.Sprintf("%s %d %s %s %v", u.Name(), u.Level(), u.Readiness(), strings.Join(kinds, ","), u.Rerunnable()),
		)
	}
	want := []string{
		"db 0 rollout ServiceAccount,Role,RoleBinding,Service,StatefulSet false",
		"web 0 rollout Service,Deployment,Ingress,PodDisruptionBudget false",
		"migrate 1 complete Job true",
		"api 2 rollout Service,Deployment,Ingress false",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("workload units:\n got %+v\nwant %+v", got, want)
	}
	host := p.Units(identity.ScopeHost)
	if len(host) != 1 || host[0].Name() != "exposure/bindings" || len(host[0].Objects()) != 2 {
		t.Fatalf("host units = %+v", host)
	}
	if l := host[0].Objects()[0].GetLabels(); l[identity.ManagedByLabel] != "rigging" {
		t.Errorf("a contributed object lacks the identity's labels: %v", l)
	}
	if mig := p.Units(identity.ScopeWorkload)[2]; mig.Timeout() != 11*time.Minute {
		t.Errorf("migrate timeout = %v, want its 10m deadline plus a minute", mig.Timeout())
	}
	if want := []string{
		"example.dev/shop/migrate:1",
		"example.dev/shop/web:1",
		"postgres:17",
		"registry.example.dev/shop/api:0123abcd",
	}; !reflect.DeepEqual(
		p.Images(),
		want,
	) {
		t.Errorf("Images = %v", p.Images())
	}
}

// TestPodRollsWithItsSecrets changes one secret and checks that exactly the
// services using it get a new content hash.
func TestPodRollsWithItsSecrets(t *testing.T) {
	f := fixtures()["layered"]
	sp, _, p, err := build(t, f)
	if err != nil {
		t.Fatal(err)
	}
	changed, err := secret.Plan(t.Context(), sp, secret.Deps{
		Reader: existing(), Clock: clock{}, Rand: rand.NewChaCha8([32]byte{7}),
		Env: func(string) (string, bool) { return "a new value", true },
	}, secret.Options{})
	if err != nil {
		t.Fatal(err)
	}
	q, err := render.Render(sp, render.Inputs{
		Secrets: changed, ClusterID: "cluster-1234", Extensions: f.exts,
		Images: map[string]string{"api": "registry.example.dev/shop/api:0123abcd"},
	})
	if err != nil {
		t.Fatal(err)
	}
	hash := func(p *render.Plan) map[string]string {
		out := map[string]string{}
		for _, u := range p.Units(identity.ScopeWorkload) {
			for _, o := range u.Objects() {
				if h, ok, _ := unstructured.NestedString(
					o.Object,
					"spec",
					"template",
					"metadata",
					"annotations",
					"rigging.io/content-hash",
				); ok {
					out[u.Name()] = h
				}
			}
		}
		return out
	}
	a, b := hash(p), hash(q)
	if len(a) != 4 {
		t.Fatalf("found content hashes for %v, want all four workloads", a)
	}
	for svc := range a {
		rolled := a[svc] != b[svc]
		if wantRoll := svc == "api"; rolled != wantRoll {
			t.Errorf("%s rolled = %v, want %v (only api uses the env secret)", svc, rolled, wantRoll)
		}
	}
}

// TestPodRollsWithItsFiles: a file is mounted by subPath, which a running
// pod never sees change, so a changed file must change the pod template.
func TestPodRollsWithItsFiles(t *testing.T) {
	f := fixtures()["plain"]
	sp, secrets, p, err := build(t, f)
	if err != nil {
		t.Fatal(err)
	}
	web := sp.Services["web"]
	web.Settings.Files = slices.Clone(web.Settings.Files)
	web.Settings.Files[0].Content += "verbose: true\n"
	sp.Services["web"] = web
	q, err := render.Render(sp, render.Inputs{Secrets: secrets, ClusterID: "cluster-1234", Extensions: f.exts})
	if err != nil {
		t.Fatal(err)
	}
	a, b := contentHashes(p), contentHashes(q)
	if len(a) != 2 {
		t.Fatalf("found content hashes for %v, want both workloads", a)
	}
	for svc := range a {
		if rolled, want := a[svc] != b[svc], svc == "web"; rolled != want {
			t.Errorf("%s rolled = %v, want %v (only web has files)", svc, rolled, want)
		}
	}
}

func contentHashes(p *render.Plan) map[string]string {
	out := map[string]string{}
	for _, u := range p.Units(identity.ScopeWorkload) {
		for _, o := range u.Objects() {
			if h, ok, _ := unstructured.NestedString(
				o.Object, "spec", "template", "metadata", "annotations", "rigging.io/content-hash",
			); ok {
				out[u.Name()] = h
			}
		}
	}
	return out
}

func TestRenderProblems(t *testing.T) {
	f := fixtures()["layered"]
	sp, secrets, _, err := build(t, f)
	if err != nil {
		t.Fatal(err)
	}
	flat := *sp
	flat.Capabilities.Layered = false
	_, err = render.Render(&flat, render.Inputs{Secrets: secrets, Extensions: f.exts})
	got := problems(t, err)
	want := []string{
		"kubernetes.isolation: the stack asks for a dedicated control plane, and the cluster is not layered",
		"services.api.build: no image was built for the service",
		"kubernetes.extensions.exposure[0]: a host-scope contribution needs a layered cluster",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	_, err = render.Render(sp, render.Inputs{Images: map[string]string{"api": "x"}})
	if got := problems(t, err); len(got) == 0 || !strings.Contains(got[0], "not in the secret plan") {
		t.Errorf("no secret plan: %q", got)
	}
	if _, nerr := render.Render(nil, render.Inputs{}); !errors.Is(nerr, render.ErrNilSpec) {
		t.Errorf("nil spec: %v", nerr)
	}
	_, err = render.Render(sp, render.Inputs{Secrets: secrets, Images: map[string]string{"api": "x"}})
	if got := problems(t, err); len(got) != 1 || !strings.Contains(got[0], `extension "exposure"`) {
		t.Errorf("configured but unregistered extension: %q", got)
	}
}

type badExtension struct{ c render.Contribution }

func (badExtension) Name() string     { return "exposure" }
func (badExtension) NewSettings() any { return &exposureSettings{} }
func (b badExtension) Contribute(*stack.Spec, any) ([]render.Contribution, error) {
	return []render.Contribution{b.c}, nil
}

func TestBadContributions(t *testing.T) {
	f := fixtures()["layered"]
	sp, secrets, _, err := build(t, f)
	if err != nil {
		t.Fatal(err)
	}
	cm := &unstructured.Unstructured{}
	cm.SetAPIVersion("v1")
	cm.SetKind("ConfigMap")
	for _, tt := range []struct {
		want string
		c    render.Contribution
	}{
		{c: render.Contribution{Service: "nope", Scope: identity.ScopeWorkload, Objects: []*unstructured.Unstructured{cm}}, want: `no service "nope"`},
		{c: render.Contribution{Name: "a/b", Scope: identity.ScopeWorkload}, want: "needs a name without '/'"},
		{c: render.Contribution{Name: "x", Scope: "elsewhere"}, want: `unknown scope "elsewhere"`},
		{c: render.Contribution{Name: "x", Scope: identity.ScopeWorkload, Objects: []*unstructured.Unstructured{cm}}, want: "needs an apiVersion, a kind and a name"},
		{c: render.Contribution{Service: "web", Scope: identity.ScopeHost}, want: "cannot join service"},
	} {
		_, err := render.Render(sp, render.Inputs{
			Secrets: secrets, Images: map[string]string{"api": "x"}, Extensions: []render.Extension{badExtension{tt.c}},
		})
		got := problems(t, err)
		if len(got) == 0 || !strings.Contains(strings.Join(got, "\n"), tt.want) {
			t.Errorf("%+v: got %q, want %q", tt.c, got, tt.want)
		}
	}
}

func TestLoadedImagesAreNeverPulled(t *testing.T) {
	const built = "example.dev/web:3f2a"
	m := &spec.Stack{Services: map[string]spec.Service{"web": {Build: &spec.Build{Context: "."}}}}
	s, err := stack.FromModel(m, identity.Identity{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	sp, err := stack.Resolve(s, stack.ResolveInput{Env: identity.Env{Name: "demo"}})
	if err != nil {
		t.Fatal(err)
	}
	web := sp.Services["web"]
	web.Init = []stack.Container{{Name: "migrate"}}
	web.Sidecars = []stack.Container{{Name: "proxy", Image: "example.dev/proxy:1"}}
	sp.Services["web"] = web
	for _, tc := range []struct {
		want   map[string]corev1.PullPolicy
		name   string
		loaded []string
	}{
		{
			name: "pushed",
			want: map[string]corev1.PullPolicy{"web": corev1.PullIfNotPresent, "migrate": corev1.PullIfNotPresent, "proxy": corev1.PullIfNotPresent},
		},
		{
			name:   "loaded",
			loaded: []string{built},
			want:   map[string]corev1.PullPolicy{"web": corev1.PullNever, "migrate": corev1.PullNever, "proxy": corev1.PullIfNotPresent},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, err := render.Render(sp, render.Inputs{Images: map[string]string{"web": built}, Loaded: tc.loaded})
			if err != nil {
				t.Fatal(err)
			}
			got := map[string]corev1.PullPolicy{}
			for _, u := range p.Units(identity.ScopeWorkload) {
				for _, o := range u.Objects() {
					var d appsv1.Deployment
					if err := runtime.DefaultUnstructuredConverter.FromUnstructured(o.Object, &d); err != nil {
						t.Fatal(err)
					}
					pod := d.Spec.Template.Spec
					for _, c := range append(pod.InitContainers, pod.Containers...) {
						got[c.Name] = c.ImagePullPolicy
					}
				}
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestBindVolumesAreRefused(t *testing.T) {
	m := &spec.Stack{Services: map[string]spec.Service{"web": {
		Image: "w", Volumes: []spec.Volume{{Type: spec.VolumeBind, Source: "src", Target: "/src"}},
	}}}
	s, err := stack.FromModel(m, identity.Identity{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	sp, err := stack.Resolve(s, stack.ResolveInput{Env: identity.Env{Name: "demo"}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = render.Render(sp, render.Inputs{})
	want := []string{
		"services.web.volumes[0]: a bind volume cannot be honored: a cluster has no path on the developer's machine",
	}
	if got := problems(t, err); !reflect.DeepEqual(got, want) {
		t.Errorf("got %q", got)
	}
}

func problems(t *testing.T, err error) []string {
	t.Helper()
	var ve *spec.ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("got %v, want a *spec.ValidationError", err)
	}
	out := make([]string, 0, len(ve.Problems))
	for _, p := range ve.Problems {
		out = append(out, p.String())
	}
	return out
}

// TestIngressOnTheDefaultClass: on a cluster that serves Ingress through its
// default class, an exposed service's Ingress names no class.
func TestIngressOnTheDefaultClass(t *testing.T) {
	doc := "services:\n  web:\n    image: w\n    ports: [{container: 80, name: http}]\n" +
		"    kubernetes: {expose: [{port: http, host: web.example.dev}]}\n"
	s, err := stack.Load(t.Context(), stack.LoadOptions{Root: fstest.MapFS{"stack.yaml": {Data: []byte(doc)}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, rerr := stack.Resolve(s, stack.ResolveInput{Env: identity.Env{Name: "demo"}}); rerr == nil {
		t.Fatal("an exposed service resolved on a cluster that serves no Ingress")
	}
	sp, err := stack.Resolve(
		s,
		stack.ResolveInput{Env: identity.Env{Name: "demo"}, Capabilities: capability.Capabilities{DefaultIngress: true}},
	)
	if err != nil {
		t.Fatal(err)
	}
	p, err := render.Render(sp, render.Inputs{})
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, u := range p.Units(identity.ScopeWorkload) {
		for _, o := range u.Objects() {
			if o.GetKind() != "Ingress" {
				continue
			}
			found = true
			if _, set, _ := unstructured.NestedString(o.Object, "spec", "ingressClassName"); set {
				t.Errorf("the Ingress names a class: %v", o.Object["spec"])
			}
		}
	}
	if !found {
		t.Error("no Ingress was rendered")
	}
}

// TestPullPolicies: a loaded image is never pulled, a repushed one always,
// and any other when the node lacks it.
func TestPullPolicies(t *testing.T) {
	doc := "services:\n  a:\n    image: x/a:1\n  b:\n    image: x/b:1\n  c:\n    image: x/c:1\n"
	s, err := stack.Load(t.Context(), stack.LoadOptions{Root: fstest.MapFS{"stack.yaml": {Data: []byte(doc)}}})
	if err != nil {
		t.Fatal(err)
	}
	sp, err := stack.Resolve(s, stack.ResolveInput{Env: identity.Env{Name: "demo"}})
	if err != nil {
		t.Fatal(err)
	}
	p, err := render.Render(sp, render.Inputs{Loaded: []string{"x/a:1"}, Repushed: []string{"x/b:1"}})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"a": "Never", "b": "Always", "c": "IfNotPresent"}
	for _, u := range p.Units(identity.ScopeWorkload) {
		for _, o := range u.Objects() {
			if o.GetKind() != "Deployment" {
				continue
			}
			cs, _, _ := unstructured.NestedSlice(o.Object, "spec", "template", "spec", "containers")
			c, _ := cs[0].(map[string]any)
			got := c["imagePullPolicy"]
			if got != want[u.Service()] {
				t.Errorf("%s: imagePullPolicy = %v, want %s", u.Service(), got, want[u.Service()])
			}
		}
	}
}

// TestEphemeralStorage: a service's ephemeral storage bounds its own
// container's requests and limits.
func TestEphemeralStorage(t *testing.T) {
	doc := "services:\n  web:\n    image: x/w:1\n    resources: {memoryLimit: 1Gi}\n" +
		"    kubernetes: {ephemeralStorage: {request: 1Gi, limit: 4Gi}}\n"
	s, err := stack.Load(t.Context(), stack.LoadOptions{Root: fstest.MapFS{"stack.yaml": {Data: []byte(doc)}}})
	if err != nil {
		t.Fatal(err)
	}
	sp, err := stack.Resolve(s, stack.ResolveInput{Env: identity.Env{Name: "demo"}})
	if err != nil {
		t.Fatal(err)
	}
	p, err := render.Render(sp, render.Inputs{})
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range p.Units(identity.ScopeWorkload) {
		for _, o := range u.Objects() {
			if o.GetKind() != "Deployment" {
				continue
			}
			var d appsv1.Deployment
			if err := runtime.DefaultUnstructuredConverter.FromUnstructured(o.Object, &d); err != nil {
				t.Fatal(err)
			}
			r := d.Spec.Template.Spec.Containers[0].Resources
			if got := r.Requests.StorageEphemeral().String(); got != "1Gi" {
				t.Errorf("ephemeral request = %s", got)
			}
			if got := r.Limits.StorageEphemeral().String(); got != "4Gi" {
				t.Errorf("ephemeral limit = %s", got)
			}
			if got := r.Limits.Memory().String(); got != "1Gi" {
				t.Errorf("memory limit = %s", got)
			}
		}
	}
}

// TestCallerPodAnnotations: the caller may annotate a pod template under its
// own domain, which a stack file may not, but never over the content hash.
func TestCallerPodAnnotations(t *testing.T) {
	doc := "services:\n  web:\n    image: x/w:1\n"
	s, err := stack.Load(t.Context(), stack.LoadOptions{Root: fstest.MapFS{"stack.yaml": {Data: []byte(doc)}}})
	if err != nil {
		t.Fatal(err)
	}
	sp, err := stack.Resolve(s, stack.ResolveInput{Env: identity.Env{Name: "demo"}})
	if err != nil {
		t.Fatal(err)
	}
	key := sp.Identity.Domain + "/credentials"
	p, err := render.Render(sp, render.Inputs{PodAnnotations: map[string]map[string]string{"web": {key: "abc"}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range p.Units(identity.ScopeWorkload) {
		for _, o := range u.Objects() {
			if o.GetKind() != "Deployment" {
				continue
			}
			got, _, _ := unstructured.NestedString(o.Object, "spec", "template", "metadata", "annotations", key)
			if got != "abc" {
				t.Errorf("%s = %q, want abc", key, got)
			}
		}
	}
	hash := sp.Identity.ContentHashAnnotation()
	if _, err := render.Render(
		sp,
		render.Inputs{PodAnnotations: map[string]map[string]string{"web": {hash: "x"}}},
	); err == nil {
		t.Errorf("an annotation over %s rendered", hash)
	}
}

// TestSidecarOwnsItsPort: a port a sidecar declares is declared on that
// sidecar alone, and the Service still routes to it.
func TestSidecarOwnsItsPort(t *testing.T) {
	doc := "services:\n  cache:\n    image: x/c:1\n    ports: [{container: 6379}, {container: 9121}]\n" +
		"    kubernetes:\n      sidecars:\n        - {name: proxy, image: x/p:1, ports: [{container: 6379}]}\n"
	s, err := stack.Load(t.Context(), stack.LoadOptions{Root: fstest.MapFS{"stack.yaml": {Data: []byte(doc)}}})
	if err != nil {
		t.Fatal(err)
	}
	sp, err := stack.Resolve(s, stack.ResolveInput{Env: identity.Env{Name: "demo"}})
	if err != nil {
		t.Fatal(err)
	}
	p, err := render.Render(sp, render.Inputs{})
	if err != nil {
		t.Fatal(err)
	}
	ports := map[string][]int32{}
	var svcPorts []int32
	for _, u := range p.Units(identity.ScopeWorkload) {
		for _, o := range u.Objects() {
			switch o.GetKind() {
			case "Deployment":
				var d appsv1.Deployment
				if err := runtime.DefaultUnstructuredConverter.FromUnstructured(o.Object, &d); err != nil {
					t.Fatal(err)
				}
				for _, c := range d.Spec.Template.Spec.Containers {
					for _, cp := range c.Ports {
						ports[c.Name] = append(ports[c.Name], cp.ContainerPort)
					}
				}
			case "Service":
				var sv corev1.Service
				if err := runtime.DefaultUnstructuredConverter.FromUnstructured(o.Object, &sv); err != nil {
					t.Fatal(err)
				}
				for _, sp := range sv.Spec.Ports {
					svcPorts = append(svcPorts, sp.TargetPort.IntVal)
				}
			}
		}
	}
	if !slices.Equal(ports["cache"], []int32{9121}) || !slices.Equal(ports["proxy"], []int32{6379}) {
		t.Errorf("container ports = %v, want cache [9121], proxy [6379]", ports)
	}
	if !slices.Equal(svcPorts, []int32{6379, 9121}) {
		t.Errorf("Service targets = %v, want [6379 9121]", svcPorts)
	}
}

// renderPod renders doc and returns svc's pod spec and labels.
func renderPod(t *testing.T, doc, svc string) (corev1.PodSpec, map[string]string) {
	t.Helper()
	st, err := stack.Load(t.Context(), stack.LoadOptions{Root: fstest.MapFS{"stack.yaml": {Data: []byte(doc)}}})
	if err != nil {
		t.Fatal(err)
	}
	sp, err := stack.Resolve(st, stack.ResolveInput{Env: identity.Env{Name: "demo"}})
	if err != nil {
		t.Fatal(err)
	}
	p, err := render.Render(sp, render.Inputs{})
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range p.Units(identity.ScopeWorkload) {
		for _, o := range u.Objects() {
			if o.GetName() != svc || (o.GetKind() != "Deployment" && o.GetKind() != "StatefulSet") {
				continue
			}
			tmpl, _, _ := unstructured.NestedMap(o.Object, "spec", "template")
			var pt corev1.PodTemplateSpec
			if err := runtime.DefaultUnstructuredConverter.FromUnstructured(tmpl, &pt); err != nil {
				t.Fatal(err)
			}
			return pt.Spec, pt.Labels
		}
	}
	t.Fatalf("no workload %s", svc)
	return corev1.PodSpec{}, nil
}

func mountPaths(c corev1.Container) []string {
	out := make([]string, 0, len(c.VolumeMounts))
	for _, m := range c.VolumeMounts {
		out = append(out, m.MountPath)
	}
	return out
}

// TestPodDefaults: every pod is hardened, mounts its namespace but not its
// API token, requests something, and carries the instance label; sidecars
// keep files but not the service's claims.
func TestPodDefaults(t *testing.T) {
	doc := "services:\n  db:\n    image: x/d:1\n    volumes: [{type: volume, source: data, target: /data}]\n" +
		"    kubernetes:\n      files: [{path: /etc/db.conf, content: x}]\n      sidecars:\n" +
		"        - {name: exporter, image: x/e:1}\n        - {name: backup, image: x/b:1, sharedStorage: true}\n"
	pod, labels := renderPod(t, doc, "db")
	if pod.SecurityContext == nil || pod.SecurityContext.SeccompProfile == nil ||
		pod.SecurityContext.SeccompProfile.Type != corev1.SeccompProfileTypeRuntimeDefault {
		t.Errorf("pod securityContext = %+v, want RuntimeDefault seccomp", pod.SecurityContext)
	}
	if pod.AutomountServiceAccountToken == nil || *pod.AutomountServiceAccountToken {
		t.Error("the API token is mounted")
	}
	if labels["app.kubernetes.io/instance"] != "demo" {
		t.Errorf("instance label = %q", labels["app.kubernetes.io/instance"])
	}
	byName := map[string]corev1.Container{}
	for _, c := range pod.Containers {
		byName[c.Name] = c
		if sc := c.SecurityContext; sc == nil || sc.AllowPrivilegeEscalation == nil || *sc.AllowPrivilegeEscalation {
			t.Errorf("%s may escalate privileges", c.Name)
		}
		if c.Resources.Requests.Cpu().String() != "10m" || c.Resources.Requests.Memory().String() != "32Mi" {
			t.Errorf("%s requests %v, want the defaults", c.Name, c.Resources.Requests)
		}
		if !slices.Contains(mountPaths(c), "/var/run/secrets/kubernetes.io/serviceaccount") {
			t.Errorf("%s has no namespace file", c.Name)
		}
	}
	if !slices.Contains(mountPaths(byName["db"]), "/data") || !slices.Contains(mountPaths(byName["backup"]), "/data") {
		t.Errorf("db or backup lost the claim: %v / %v", mountPaths(byName["db"]), mountPaths(byName["backup"]))
	}
	if got := mountPaths(byName["exporter"]); slices.Contains(got, "/data") || !slices.Contains(got, "/etc/db.conf") {
		t.Errorf("exporter mounts %v, want the file and not the claim", got)
	}
}

// TestPodDefaultsOptOut: relaxedSecurity drops the hardening, and a lease
// holder or a service that asks keeps its API token.
func TestPodDefaultsOptOut(t *testing.T) {
	doc := "services:\n  a:\n    image: x/a:1\n    kubernetes: {relaxedSecurity: true, serviceAccountToken: true}\n" +
		"  b:\n    image: x/b:1\n    resources: {memoryLimit: 64Mi}\n    kubernetes: {leases: {read: true}}\n"
	pod, _ := renderPod(t, doc, "a")
	if pod.SecurityContext != nil || pod.Containers[0].SecurityContext != nil {
		t.Errorf("relaxed pod is hardened: %+v %+v", pod.SecurityContext, pod.Containers[0].SecurityContext)
	}
	if pod.AutomountServiceAccountToken != nil {
		t.Error("a service that asks for the token does not get it")
	}
	pod, _ = renderPod(t, doc, "b")
	if pod.AutomountServiceAccountToken != nil {
		t.Error("a lease reader does not get its token")
	}
	if _, set := pod.Containers[0].Resources.Requests[corev1.ResourceMemory]; set {
		t.Error("a default memory request was added beside a stated limit")
	}
}
