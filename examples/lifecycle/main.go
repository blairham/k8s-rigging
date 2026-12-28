// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Command lifecycle is an example of embedding k8s-rigging: it loads a
// stack, brings it up on the cluster a kubeconfig names, prints its
// endpoints, status and description, and tears it down.
//
//	go run ./examples/lifecycle -kubeconfig ~/.kube/config -dir ./my-stack
//
// It uses the cluster you point it at, as is: name a scratch cluster.
// k8s-rigging has no CLI of its own; tools such as kind-compose run the
// engine, and this program shows the library calls they make.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"

	clusters "github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/existing"
	"github.com/blairham/stack-spec/engine"

	rigging "github.com/blairham/k8s-rigging"
	"github.com/blairham/k8s-rigging/cluster"
	"github.com/blairham/k8s-rigging/stack"
)

func main() {
	os.Exit(mainCode())
}

func mainCode() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "lifecycle:", err) //nolint:errcheck // the error is already being reported
		return 1
	}
	return 0
}

// flags are the program's options.
type flags struct {
	kubeconfig, dir, env string
	keep                 bool
}

func parse(args []string, out io.Writer) (flags, error) {
	var f flags
	fs := flag.NewFlagSet("lifecycle", flag.ContinueOnError)
	fs.SetOutput(out)
	fs.StringVar(&f.kubeconfig, "kubeconfig", "", "the kubeconfig whose current context names the cluster (required)")
	fs.StringVar(&f.dir, "dir", ".", "the directory holding stack.yaml")
	fs.StringVar(&f.env, "env", "", "the environment's name (default the stack's)")
	fs.BoolVar(&f.keep, "keep", false, "leave the environment up")
	if err := fs.Parse(args); err != nil {
		return f, err
	}
	if f.kubeconfig == "" {
		return f, errors.New("-kubeconfig is required")
	}
	return f, nil
}

// run is the whole program, so the example's test drives it as written.
func run(ctx context.Context, args []string, out io.Writer) (err error) {
	f, err := parse(args, out)
	if err != nil {
		return err
	}
	kc, err := filepath.Abs(f.kubeconfig)
	if err != nil {
		return err
	}
	root, err := filepath.Abs(f.dir)
	if err != nil {
		return err
	}

	// 1. Load and validate the stack: the model and its kubernetes blocks.
	st, err := stack.Load(ctx, stack.LoadOptions{Root: os.DirFS(root)})
	if err != nil {
		return err
	}

	// 2. A session on the cluster, through cluster-providers' existing
	//    provider, which uses the cluster as it finds it.
	p, err := existing.New(existing.Options{Kubeconfig: kc})
	if err != nil {
		return err
	}
	ps, err := p.Open(ctx, clusters.Ref{})
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, ps.Close()) }()

	// 3. The engine. A tool passes its own identity, secrets and, to build
	//    images, a Builder and the project directory.
	eng, err := rigging.New(rigging.Options{})
	if err != nil {
		return err
	}
	w := &printer{out: out}
	err = lifecycle(ctx, eng, cluster.FromProvider(ps), engine.Ref{Name: cmpOr(f.env, st.Model.Name)}, st, f.keep, w)
	return errors.Join(err, w.err)
}

// lifecycle is what a host does with the engine: up, read back, down.
func lifecycle(
	ctx context.Context,
	eng *rigging.Engine,
	sess engine.Session,
	ref engine.Ref,
	st *stack.Stack,
	keep bool,
	w *printer,
) error {
	events := engine.EventFunc(func(e engine.Event) { w.printf("[%s] %s %s\n", e.Phase, e.Service, e.Message) })
	got, err := eng.Up(ctx, st.Model, sess, ref, engine.UpOptions{Events: events})
	if err != nil {
		return err
	}
	for _, ep := range got.Endpoints {
		w.printf("endpoint %s %s\n", ep.Service, ep.URL)
	}
	status, err := eng.Status(ctx, sess, ref)
	if err != nil {
		return err
	}
	for _, s := range status.Services {
		w.printf("status %s %s %d/%d\n", s.Name, s.State, s.Ready, s.Replicas)
	}
	desc, err := eng.Describe(ctx, sess, ref)
	if err != nil {
		return err
	}
	for _, s := range desc.Services {
		w.printf("service %s %v\n", s.Name, s.Objects)
	}
	if keep {
		return nil
	}
	if err := eng.Down(ctx, sess, ref, engine.DownOptions{}); err != nil {
		return err
	}
	w.printf("down\n")
	return nil
}

// printer writes lines and keeps the first write error.
type printer struct {
	out io.Writer
	err error
}

func (p *printer) printf(format string, args ...any) {
	if _, err := fmt.Fprintf(p.out, format, args...); err != nil && p.err == nil {
		p.err = err
	}
}

func cmpOr(v, def string) string {
	if v == "" {
		return def
	}
	return v
}
