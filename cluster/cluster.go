// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package cluster turns a stack-spec engine session into clients, and
// answers what the engine needs to know about the cluster behind it: its
// capabilities and a stable ID.
//
// A provider that knows its cluster's capabilities says so by making its
// session a [CapabilitySource]. For any other session they are read from
// the cluster, never guessed from a context name.
package cluster

import (
	"context"
	"fmt"
	"slices"

	"github.com/blairham/stack-spec/engine"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/discovery/cached/memory"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/restmapper"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/blairham/k8s-rigging/capability"
)

// DefaultIngressClassAnnotation marks the cluster's default IngressClass.
const DefaultIngressClassAnnotation = "ingressclass.kubernetes.io/is-default-class"

// Clients reach one cluster.
type Clients struct {
	Config    *rest.Config
	Kube      kubernetes.Interface
	Dynamic   dynamic.Interface
	Discovery discovery.DiscoveryInterface
	Mapper    meta.ResettableRESTMapper
}

// The request rate NewClients allows when cfg sets none. client-go's own
// default, five a second, makes a teardown sweep over every served kind
// take many seconds.
const (
	defaultQPS   = 50
	defaultBurst = 100
)

// NewClients makes the clients for cfg, which it does not change.
func NewClients(cfg *rest.Config) (*Clients, error) {
	cfg = rest.CopyConfig(cfg)
	if cfg.QPS == 0 {
		cfg.QPS, cfg.Burst = defaultQPS, defaultBurst
	}
	// client-go would otherwise log the API server's warnings to standard
	// error, and the library never writes to the process's streams. A
	// caller that wants them sets its own handler.
	if cfg.WarningHandler == nil && cfg.WarningHandlerWithContext == nil {
		cfg.WarningHandler = rest.NoWarnings{}
	}
	kube, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	disco := kube.Discovery()
	return &Clients{
		Config: cfg, Kube: kube, Dynamic: dyn, Discovery: disco,
		Mapper: restmapper.NewDeferredDiscoveryRESTMapper(memory.NewMemCacheClient(disco)),
	}, nil
}

// Connect makes the clients for a session, from the kubeconfig it hands
// out. The kubeconfig is read as given: no file, environment variable or
// default location is consulted.
func Connect(ctx context.Context, sess engine.Session) (*Clients, error) {
	kc, err := sess.Kubeconfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("cluster: the session's kubeconfig: %w", err)
	}
	cfg, err := clientcmd.RESTConfigFromKubeConfig(kc)
	if err != nil {
		return nil, fmt.Errorf("cluster: the session's kubeconfig: %w", err)
	}
	return NewClients(cfg)
}

// CapabilitySource is a session that knows its cluster's capabilities.
type CapabilitySource interface {
	Capabilities(ctx context.Context) (capability.Capabilities, error)
}

// Capabilities returns what the session's cluster offers: what the session
// says, when it is a [CapabilitySource], or else what [Discover] reads.
func Capabilities(ctx context.Context, sess engine.Session, c *Clients) (capability.Capabilities, error) {
	if src, ok := sess.(CapabilitySource); ok {
		caps, err := src.Capabilities(ctx)
		if err != nil {
			return capability.Capabilities{}, err
		}
		if caps.Registry == nil {
			if caps.Registry, err = LocalRegistry(ctx, c.Kube); err != nil {
				return capability.Capabilities{}, err
			}
		}
		return caps, caps.Validate()
	}
	return Discover(ctx, c)
}

// Discover reads what it can of a cluster's capabilities from the cluster
// itself: its default IngressClass (or its only one), and the local
// registry it publishes by KEP-1755 ([LocalRegistry]). Everything it
// cannot read stays unset, which means "not offered".
func Discover(ctx context.Context, c *Clients) (capability.Capabilities, error) {
	var caps capability.Capabilities
	reg, err := LocalRegistry(ctx, c.Kube)
	if err != nil {
		return caps, err
	}
	caps.Registry = reg
	list, err := c.Kube.NetworkingV1().IngressClasses().List(ctx, metav1.ListOptions{})
	if err != nil {
		return caps, fmt.Errorf("cluster: listing IngressClasses: %w", err)
	}
	var names, defaults []string
	for _, ic := range list.Items {
		names = append(names, ic.Name)
		if ic.Annotations[DefaultIngressClassAnnotation] == "true" {
			defaults = append(defaults, ic.Name)
		}
	}
	slices.Sort(defaults)
	switch {
	case len(defaults) > 0:
		caps.IngressClass = defaults[0]
	case len(names) == 1:
		caps.IngressClass = names[0]
	}
	return caps, nil
}

// ID returns a stable identity for the cluster: the session's own ID when
// it has one, or else the UID of the kube-system namespace, which lives as
// long as the cluster does.
func ID(ctx context.Context, sess engine.Session, c *Clients) (string, error) {
	if id := sess.Cluster().ID; id != "" {
		return id, nil
	}
	ns, err := c.Kube.CoreV1().Namespaces().Get(ctx, metav1.NamespaceSystem, metav1.GetOptions{})
	if err != nil {
		return "", fmt.Errorf("cluster: reading its ID: %w", err)
	}
	return string(ns.UID), nil
}
