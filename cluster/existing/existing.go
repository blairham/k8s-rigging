// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package existing is the cluster provider for a cluster that already
// exists: one context of a kubeconfig. It creates nothing and deletes
// nothing, and it never changes the kubeconfig it reads; its session hands
// out a kubeconfig holding that one context alone.
package existing

import (
	"context"
	"fmt"
	"os"
	"slices"

	"github.com/blairham/stack-spec/backends"
	"github.com/blairham/stack-spec/engine"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"

	"github.com/blairham/k8s-rigging/cluster"
)

// Name is the provider's name in backends.yaml.
const Name = "existing"

// Error is a constant error, so sentinel errors are immutable values.
type Error string

// Error returns the message.
func (e Error) Error() string { return string(e) }

// ErrNoKubeconfig means no kubeconfig file was named. The library never
// looks for one: the caller decides where it is.
const ErrNoKubeconfig Error = "existing: no kubeconfig file was named"

// Options choose the cluster.
type Options struct {
	// Kubeconfig is the path of the kubeconfig file.
	Kubeconfig string `yaml:"kubeconfig" long:"kubeconfig" value-name:"PATH" description:"kubeconfig file of the existing cluster"`
	// Context is the context to use; empty means the file's current one.
	Context string `yaml:"context" long:"context" value-name:"NAME" description:"kubeconfig context of the existing cluster"`
}

// Entry describes the provider to the backends package.
func Entry() backends.Entry {
	return backends.Entry{Name: Name, Options: func() any { return &Options{} }}
}

// Open reads the kubeconfig opts names and connects to its context.
func Open(ctx context.Context, opts *Options) (*Session, error) {
	if opts == nil || opts.Kubeconfig == "" {
		return nil, ErrNoKubeconfig
	}
	data, err := os.ReadFile(opts.Kubeconfig)
	if err != nil {
		return nil, fmt.Errorf("existing: %w", err)
	}
	return New(ctx, data, opts.Context)
}

// ContextError means the kubeconfig has no such context.
type ContextError struct {
	Context string
	Known   []string
}

func (e *ContextError) Error() string {
	if e.Context == "" {
		return "existing: the kubeconfig has no current context; name one"
	}
	return fmt.Sprintf("existing: the kubeconfig has no context %q (it has %v)", e.Context, e.Known)
}

// New connects to context of the kubeconfig in data, or to its current
// context when context is empty, and reads the cluster's ID.
func New(ctx context.Context, data []byte, contextName string) (*Session, error) {
	name, kc, err := narrow(data, contextName)
	if err != nil {
		return nil, err
	}
	s := &Session{name: name, kubeconfig: kc}
	clients, err := cluster.Connect(ctx, s)
	if err != nil {
		return nil, err
	}
	id, err := cluster.ID(ctx, s, clients)
	if err != nil {
		return nil, err
	}
	s.id = id
	return s, nil
}

// narrow returns the context's name and a kubeconfig holding it alone, as
// the current context.
func narrow(data []byte, name string) (string, []byte, error) {
	cfg, err := clientcmd.Load(data)
	if err != nil {
		return "", nil, fmt.Errorf("existing: reading the kubeconfig: %w", err)
	}
	if name == "" {
		name = cfg.CurrentContext
	}
	c, ok := cfg.Contexts[name]
	if !ok || name == "" {
		known := make([]string, 0, len(cfg.Contexts))
		for k := range cfg.Contexts {
			known = append(known, k)
		}
		return "", nil, &ContextError{Context: name, Known: slices.Sorted(slices.Values(known))}
	}
	out := clientcmdapi.NewConfig()
	out.Contexts[name] = c
	if cl, ok := cfg.Clusters[c.Cluster]; ok {
		out.Clusters[c.Cluster] = cl
	}
	if ai, ok := cfg.AuthInfos[c.AuthInfo]; ok {
		out.AuthInfos[c.AuthInfo] = ai
	}
	out.CurrentContext = name
	kc, err := clientcmd.Write(*out)
	if err != nil {
		return "", nil, err
	}
	return name, kc, nil
}

// Session is a session to an existing cluster.
type Session struct {
	name, id   string
	kubeconfig []byte
}

// Cluster names the cluster: the provider, the context and the cluster's
// ID.
func (s *Session) Cluster() engine.Cluster {
	return engine.Cluster{Provider: Name, Name: s.name, ID: s.id}
}

// Kubeconfig returns a kubeconfig holding the one context.
func (s *Session) Kubeconfig(context.Context) ([]byte, error) {
	return append([]byte(nil), s.kubeconfig...), nil
}
