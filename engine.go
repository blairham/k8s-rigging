// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package rigging

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/blairham/stack-spec/backends"
	"github.com/blairham/stack-spec/engine"
	spec "github.com/blairham/stack-spec/stack"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/blairham/k8s-rigging/apply"
	"github.com/blairham/k8s-rigging/capability"
	"github.com/blairham/k8s-rigging/cluster"
	"github.com/blairham/k8s-rigging/identity"
	"github.com/blairham/k8s-rigging/image"
	"github.com/blairham/k8s-rigging/inspect"
	"github.com/blairham/k8s-rigging/render"
	"github.com/blairham/k8s-rigging/secret"
	"github.com/blairham/k8s-rigging/stack"
)

// EngineName is the engine's name in a registry and in backends.yaml.
const EngineName = "k8s-rigging"

// Error is a constant error, so sentinel errors are immutable values.
type Error string

// Error returns the message.
func (e Error) Error() string { return string(e) }

// The sentinel errors.
const (
	// ErrKeepVolumes means Down was asked to keep volumes. An environment's
	// volumes live in its namespace, which Down removes.
	ErrKeepVolumes Error = "rigging: keeping volumes on Down is not supported"
	// ErrNotScalable means the service is a Job.
	ErrNotScalable Error = "rigging: a Job runs to completion and cannot be scaled or restarted"
)

// Options configure an Engine.
type Options struct {
	// Identity is who the engine acts as; the zero value means
	// [identity.Default].
	Identity identity.Identity
	// Clock and Rand drive secret generation; nil means the system's.
	Clock secret.Clock
	Rand  io.Reader
	// Env supplies values for secrets taken from the caller. Nil supplies
	// none.
	Env func(name string) (string, bool)
	// Protect reports namespaces nothing may change.
	Protect func(namespace string) bool
	// Extensions contribute objects of their own.
	Extensions []render.Extension
	// Poll is how often a deletion and the in-cluster registry's pod are
	// checked; zero means a second. Readiness is watched, not polled.
	Poll time.Duration
	// Adopt takes over objects and Secrets this tool did not create.
	Adopt bool

	// Builder builds the images of services with a build. Nil means the
	// engine builds nothing, and does not claim the build feature.
	Builder *image.Builder
	// ProjectDir is the directory build contexts are relative to.
	// Required with a Builder.
	ProjectDir string
	// Registry is where built images are pushed and pulled from. Nil
	// means the cluster's own (from the session, or published by
	// KEP-1755), else the in-cluster registry when InClusterRegistry is
	// set; with none of these, Up refuses a stack with a build with a
	// *NoRegistryError.
	Registry *capability.Registry
	// InClusterRegistry runs a registry inside the cluster when it has
	// none of its own ([image.InCluster]).
	InClusterRegistry bool
}

// NoRegistryError means a stack builds images and the cluster has no
// registry to push them to.
type NoRegistryError struct {
	Services []string
}

// Error names the services and the ways to give the engine a registry.
func (e *NoRegistryError) Error() string {
	return fmt.Sprintf("rigging: services %s are built, but the cluster has no registry: "+
		"set the engine's registry, use a cluster that publishes one (KEP-1755), "+
		"or turn on the in-cluster registry", strings.Join(e.Services, ", "))
}

// Engine is k8s-rigging as a stack-spec engine. It is safe for concurrent
// use.
type Engine struct {
	decoders map[string]stack.ExtensionDecoder
	opts     Options
}

type systemClock struct{}

func (systemClock) Now() time.Time { return time.Now() }

// New makes an Engine.
func New(opts Options) (*Engine, error) {
	if opts.Identity == (identity.Identity{}) {
		opts.Identity = identity.Default()
	}
	if err := opts.Identity.Validate(); err != nil {
		return nil, err
	}
	if opts.Clock == nil {
		opts.Clock = systemClock{}
	}
	if opts.Rand == nil {
		opts.Rand = rand.Reader
	}
	decoders := map[string]stack.ExtensionDecoder{}
	for _, x := range opts.Extensions {
		if _, dup := decoders[x.Name()]; dup {
			return nil, fmt.Errorf("rigging: two extensions are named %q", x.Name())
		}
		decoders[x.Name()] = x
	}
	return &Engine{opts: opts, decoders: decoders}, nil
}

// Driver registers the engine in a stack-spec engine registry. The engine
// takes no options there: what it needs is given here.
func Driver(opts Options) engine.Driver { return driver{opts: opts} }

type driver struct{ opts Options }

func (driver) Name() string                      { return EngineName }
func (driver) Options() any                      { return nil }
func (d driver) Open(any) (engine.Engine, error) { return New(d.opts) }

// Entry describes the engine to the backends package.
func Entry() backends.Entry { return backends.Entry{Name: EngineName} }

// Name returns [EngineName].
func (*Engine) Name() string { return EngineName }

// Capabilities reports what the engine does. It builds images only when
// given a Builder and a ProjectDir, and does not publish host ports.
func (e *Engine) Capabilities() engine.Capabilities {
	features := []engine.Feature{
		engine.FeatureExec, engine.FeatureFiles, engine.FeatureFSGroup, engine.FeatureInit,
		engine.FeatureKill, engine.FeatureLogs, engine.FeatureReadiness, engine.FeatureRestart,
		engine.FeatureScale, engine.FeatureSecrets, engine.FeatureSidecars, engine.FeatureVolumes,
	}
	if e.builds() {
		features = append(features, engine.FeatureBuild)
		slices.Sort(features)
	}
	return engine.Capabilities{Features: features, Blocks: []spec.BlockKind{spec.Kubernetes}}
}

func (e *Engine) builds() bool { return e.opts.Builder != nil && e.opts.ProjectDir != "" }

// built lists the services of s with a build, sorted.
func built(s *spec.Stack) []string {
	var out []string
	for name, svc := range s.Services {
		if svc.Build != nil {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// registry decides where built images go: the engine's own, the
// cluster's, or the in-cluster registry (started only when start is set,
// so a plan creates nothing). The returned function ends what was started.
func (e *Engine) registry(
	ctx context.Context,
	s *spec.Stack,
	caps capability.Capabilities,
	c *cluster.Clients,
	start bool,
) (capability.Registry, func(), error) {
	noop := func() {}
	switch {
	case e.opts.Registry != nil:
		return *e.opts.Registry, noop, nil
	case caps.Registry != nil:
		return *caps.Registry, noop, nil
	case !e.opts.InClusterRegistry:
		return capability.Registry{}, nil, &NoRegistryError{Services: built(s)}
	}
	ic := image.InCluster{
		Kube: c.Kube, Config: c.Config, Namespace: e.opts.Identity.Name + "-" + image.InClusterName,
		Labels: map[string]string{e.opts.Identity.OwnedNamespaceAnnotation(): "true"},
		Poll:   e.opts.Poll,
	}
	if !start {
		// A plan names where nodes would pull from, without creating it.
		return capability.Registry{Push: image.InClusterName, Pull: "localhost:node-port"}, noop, nil
	}
	return ic.Start(ctx)
}

// images builds and pushes the stack's images, or with build unset only
// names them, and returns the reference to run for each built service.
func (e *Engine) images(
	ctx context.Context,
	s *spec.Stack,
	sess engine.Session,
	c *cluster.Clients,
	build bool,
	emit func(engine.Event),
) (map[string]string, error) {
	if len(built(s)) == 0 || !e.builds() {
		// Nothing built: render runs every image as written.
		return map[string]string{}, nil
	}
	caps, err := cluster.Capabilities(ctx, sess, c)
	if err != nil {
		return nil, err
	}
	reg, stop, err := e.registry(ctx, s, caps, c, build)
	if err != nil {
		return nil, err
	}
	defer stop()
	if !build {
		return image.Refs(e.opts.ProjectDir, s, reg, e.opts.Builder.Platform)
	}
	return e.opts.Builder.Ensure(ctx, e.opts.ProjectDir, s, reg, emit)
}

// Check refuses a stack the engine cannot run, changing nothing: what
// stack-spec's shared check finds, and every problem in its kubernetes
// blocks; and a session it cannot run on (a *engine.SessionKindError). A
// nil session checks the stack alone.
func (e *Engine) Check(_ context.Context, s *spec.Stack, sess engine.Session) error {
	// A session it cannot run on (a docker session) is refused before
	// the stack is looked at.
	if sess != nil {
		if err := engine.CheckSession(EngineName, e.Capabilities(), sess); err != nil {
			return err
		}
	}
	var problems []error
	var ce *engine.CheckError
	if err := engine.CheckStack(EngineName, e.Capabilities(), s); errors.As(err, &ce) {
		problems = append(problems, ce.Problems...)
	}
	if _, err := stack.FromModel(s, e.opts.Identity, e.decoders); err != nil {
		problems = append(problems, splitProblems(err)...)
	}
	if len(problems) == 0 {
		return nil
	}
	return &engine.CheckError{Engine: EngineName, Problems: problems}
}

// splitProblems gives each problem of a validation error its own error, so
// the check error prints every problem on its own indented line. Each stays
// a *spec.ValidationError, for callers that look for one.
func splitProblems(err error) []error {
	var ve *spec.ValidationError
	if !errors.As(err, &ve) || len(ve.Problems) < 2 {
		return []error{err}
	}
	out := make([]error, len(ve.Problems))
	for i, p := range ve.Problems {
		out[i] = &spec.ValidationError{Problems: []spec.Problem{p}}
	}
	return out
}

// Plan is everything Up would make, decided against the cluster without
// changing it.
type Plan struct {
	// Render is the objects, by scope and unit.
	Render *render.Plan
	// Secrets are the Secrets, without their values when printed.
	Secrets *secret.Set
	// Spec is the stack resolved for the environment.
	Spec *stack.Spec
	// Warnings are what the stack uses that still works but is
	// deprecated; Up reports each as a check event.
	Warnings []spec.Problem
}

// Plan makes the plan for s as ref on the session's cluster. It reads the
// cluster and never creates anything.
func (e *Engine) Plan(ctx context.Context, s *spec.Stack, sess engine.Session, ref engine.Ref) (*Plan, error) {
	c, err := cluster.Connect(ctx, sess)
	if err != nil {
		return nil, err
	}
	images, err := e.images(ctx, s, sess, c, false, nil)
	if err != nil {
		return nil, err
	}
	return e.plan(ctx, s, sess, c, ref, images)
}

type noPorts struct{}

func (noPorts) HostPort(string, string) (int, bool) { return 0, false }

func envOf(ref engine.Ref) identity.Env { return identity.Env{Name: ref.Name, Owner: ref.Owner} }

func (e *Engine) plan(
	ctx context.Context,
	s *spec.Stack,
	sess engine.Session,
	c *cluster.Clients,
	ref engine.Ref,
	images map[string]string,
) (*Plan, error) {
	caps, err := cluster.Capabilities(ctx, sess, c)
	if err != nil {
		return nil, err
	}
	id, err := cluster.ID(ctx, sess, c)
	if err != nil {
		return nil, err
	}
	st, err := stack.FromModel(s, e.opts.Identity, e.decoders)
	if err != nil {
		return nil, err
	}
	sp, err := stack.Resolve(st, stack.ResolveInput{Env: envOf(ref), Capabilities: caps, Ports: noPorts{}})
	if err != nil {
		return nil, err
	}
	set, err := secret.Plan(ctx, sp, secret.Deps{
		Reader: secretReader{c.Kube}, Clock: e.opts.Clock, Rand: e.opts.Rand, Env: e.opts.Env,
	}, secret.Options{Adopt: e.opts.Adopt})
	if err != nil {
		return nil, err
	}
	p, err := render.Render(sp, render.Inputs{
		Secrets: set, ClusterID: id, Extensions: e.opts.Extensions, Images: images,
	})
	if err != nil {
		return nil, err
	}
	return &Plan{Render: p, Secrets: set, Spec: sp, Warnings: st.Warnings}, nil
}

type secretReader struct{ kube kubernetes.Interface }

func (r secretReader) Secret(ctx context.Context, ns, name string) (*corev1.Secret, error) {
	s, err := r.kube.CoreV1().Secrets(ns).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, nil //nolint:nilnil // secret.Reader's contract: nil means absent
	}
	return s, err
}

func target(c *cluster.Clients, id string) *apply.Target {
	return &apply.Target{Dynamic: c.Dynamic, Mapper: c.Mapper, Discovery: c.Discovery, ClusterID: id}
}

// sink turns the engine's events into the caller's, timestamped.
func (e *Engine) sink(s engine.EventSink) func(engine.Event) {
	return func(ev engine.Event) {
		if s != nil {
			ev.Time = e.opts.Clock.Now()
			s.Event(ev)
		}
	}
}

func applyEvent(a apply.Event) engine.Event {
	phase := engine.PhaseApply
	switch a.Type {
	case apply.EventWaiting, apply.EventReady:
		phase = engine.PhaseWait
	case apply.EventDeleted:
		phase = engine.PhaseRemove
	default:
	}
	msg := string(a.Type)
	if a.Object.Name != "" {
		msg += " " + a.Object.String()
	}
	if a.Message != "" {
		msg += ": " + a.Message
	}
	return engine.Event{Phase: phase, Service: a.Unit, Message: msg}
}

// removeEvent is applyEvent for Down, where pruning and waiting are both
// part of removing the environment.
func removeEvent(a apply.Event) engine.Event {
	ev := applyEvent(a)
	ev.Phase = engine.PhaseRemove
	return ev
}

// Up brings s up as ref and returns once every service is ready.
func (e *Engine) Up(
	ctx context.Context,
	s *spec.Stack,
	sess engine.Session,
	ref engine.Ref,
	opts engine.UpOptions,
) (*engine.Environment, error) {
	emit := e.sink(opts.Events)
	emit(engine.Event{Phase: engine.PhaseCheck, Message: "checking the stack"})
	if err := e.Check(ctx, s, sess); err != nil {
		return nil, err
	}
	c, err := cluster.Connect(ctx, sess)
	if err != nil {
		return nil, err
	}
	images, err := e.images(ctx, s, sess, c, true, emit)
	if err != nil {
		emit(engine.Event{Phase: engine.PhaseFailure, Message: err.Error()})
		return nil, err
	}
	p, err := e.plan(ctx, s, sess, c, ref, images)
	if err != nil {
		return nil, err
	}
	for _, w := range p.Warnings {
		emit(engine.Event{Phase: engine.PhaseCheck, Message: w.String()})
	}
	_, err = apply.Apply(ctx, p.Render, p.Secrets.Objects(p.Spec.Identity, p.Spec.Env),
		apply.Targets{Workload: target(c, p.Render.ClusterID())},
		apply.Options{
			Adopt: e.opts.Adopt, Protect: e.opts.Protect, Poll: e.opts.Poll,
			Events: func(a apply.Event) { emit(applyEvent(a)) },
		})
	if err != nil {
		emit(engine.Event{Phase: engine.PhaseFailure, Message: err.Error()})
		return nil, err
	}
	eps, err := e.endpoints(ctx, c, ref)
	if err != nil {
		return nil, err
	}
	emit(engine.Event{Phase: engine.PhaseDone, Message: "every service is ready"})
	return &engine.Environment{Ref: ref, Engine: EngineName, Cluster: sess.Cluster(), Endpoints: eps}, nil
}

// Down removes the environment, and waits for its namespace to go.
func (e *Engine) Down(ctx context.Context, sess engine.Session, ref engine.Ref, opts engine.DownOptions) error {
	if opts.KeepVolumes {
		return ErrKeepVolumes
	}
	c, err := cluster.Connect(ctx, sess)
	if err != nil {
		return err
	}
	emit := e.sink(opts.Events)
	_, err = apply.Down(ctx, e.opts.Identity, envOf(ref), apply.Targets{Workload: target(c, "")}, apply.DownOptions{
		Protect: e.opts.Protect, Poll: e.opts.Poll, Wait: true,
		Events: func(a apply.Event) { emit(removeEvent(a)) },
	})
	if err != nil {
		return err
	}
	emit(engine.Event{Phase: engine.PhaseDone, Message: "removed"})
	return nil
}

// List returns every environment of the engine's identity on the
// session's cluster.
func (e *Engine) List(ctx context.Context, sess engine.Session, opts inspect.Options) ([]inspect.Environment, error) {
	c, err := cluster.Connect(ctx, sess)
	if err != nil {
		return nil, err
	}
	return inspect.List(ctx, c.Dynamic, e.opts.Identity, opts)
}
