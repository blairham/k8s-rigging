// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"fmt"
	"maps"
	"slices"
	"strconv"

	spec "github.com/blairham/stack-spec/stack"
	"k8s.io/apimachinery/pkg/api/validate/content"

	"github.com/blairham/k8s-rigging/capability"
	"github.com/blairham/k8s-rigging/identity"
)

// PortAssignment is the host ports chosen for one environment, by service
// and [PortKey]. A port store's assignment satisfies it; Resolve only reads
// it, so choosing ports stays outside the pure phase.
type PortAssignment interface {
	HostPort(service, port string) (int, bool)
}

// PortKey names a port within its service: its name, or else its container
// port, followed by "/udp" for UDP.
func PortKey(p spec.Port) string {
	if p.Name != "" {
		return p.Name
	}
	k := strconv.Itoa(p.Container)
	if p.Protocol == spec.UDP {
		k += "/udp"
	}
	return k
}

// ResolveInput is everything Resolve needs besides the stack.
type ResolveInput struct {
	// Ports are the host ports chosen for the environment. Nil means none.
	Ports PortAssignment
	// Env names the environment.
	Env identity.Env
	// Capabilities are what the cluster offers.
	Capabilities capability.Capabilities
	// Namespace, when set, is the environment's namespace, in place of the
	// one the identity derives from Env: for a tool that already names its
	// environments' namespaces its own way.
	Namespace string
}

// Spec is a stack resolved for one environment on one cluster: every name
// is concrete and every token expanded. It is what rendering reads.
type Spec struct {
	Stack        *Stack
	Services     map[string]ResolvedService
	Identity     identity.Identity
	Env          identity.Env
	Namespace    string
	Context      string
	Isolation    Isolation
	Levels       [][]string
	Capabilities capability.Capabilities
}

// ResolvedService is one service, resolved.
type ResolvedService struct {
	// Environment holds the service's environment values, tokens expanded.
	Environment map[string]string
	// NodeGroup is the group of nodes the service runs on. Nil means any.
	NodeGroup *capability.NodeGroup
	// Name is the service's name.
	Name string
	// Namespace is the namespace the service's objects go in: see
	// [Spec.ServiceNamespace].
	Namespace string
	// LeaseNamespace is where the service's lease Role and RoleBinding go,
	// when it is granted Leases.
	LeaseNamespace string
	// Ports are the service's ports with their host ports.
	Ports []ResolvedPort
	// Expose are the service's routes, hosts expanded.
	Expose []Expose
	// Init are the service's init containers, environment tokens expanded.
	Init []Container
	// Sidecars are the service's sidecar containers, environment tokens
	// expanded.
	Sidecars []Container
	// Settings are its Kubernetes settings, as loaded.
	Settings Service
	// Model is the service as the model declares it.
	Model spec.Service
	// Level is its dependency level, from zero.
	Level int
}

// ResolvedPort is a port and the host port it is reached at, if any.
type ResolvedPort struct {
	// Key is the port's [PortKey].
	Key string
	// Port is the port as declared.
	Port spec.Port
	// Host is the port on the developer's machine; zero means none.
	Host int
}

// Resolve resolves s for one environment. It is pure: it reads only its
// arguments and changes neither. Every problem is returned at once, as a
// *spec.ValidationError: an environment name that forms no namespace, a
// host port asked for but not assigned, an exposed service on a cluster
// without Ingress, and a node group the cluster does not offer.
func Resolve(s *Stack, in ResolveInput) (*Spec, error) {
	if s == nil || s.Model == nil {
		return nil, ErrNilModel
	}
	if err := in.Capabilities.Validate(); err != nil {
		return nil, err
	}
	id := s.Identity
	if id == (identity.Identity{}) {
		id = identity.Default()
	}
	r := &resolver{in: in, id: id, isolation: s.Isolation}
	ns, err := id.Namespace(in.Env)
	if err != nil {
		r.errorf("", "%v", err)
	}
	if in.Namespace != "" {
		ns = in.Namespace
		if errs := content.IsDNS1123Label(ns); len(errs) > 0 {
			r.errorf("", "the namespace %q is not a valid namespace name", ns)
		}
	}
	r.ns = ns
	labels := id.Labels(in.Env)
	r.values = map[Token]string{
		TokenEnvironment: labels[id.EnvironmentLabel()],
		TokenOwner:       labels[id.OwnerLabel()],
		TokenNamespace:   ns,
	}
	out := &Spec{
		Stack:        s,
		Identity:     id,
		Env:          in.Env,
		Namespace:    ns,
		Context:      id.ContextName(in.Env),
		Isolation:    s.Isolation,
		Capabilities: in.Capabilities,
		Services:     map[string]ResolvedService{},
	}
	levels, ok := r.levels(s.Model)
	for _, name := range slices.Sorted(maps.Keys(s.Model.Services)) {
		svc := r.service(name, s.Model.Services[name], s.Services[name])
		svc.Level = levels[name]
		out.Services[name] = svc
	}
	if ok {
		out.Levels = group(levels)
	}
	if len(r.problems) > 0 {
		return nil, &spec.ValidationError{Problems: r.problems}
	}
	return out, nil
}

type resolver struct {
	values    map[Token]string
	id        identity.Identity
	ns        string
	isolation Isolation
	problems  []spec.Problem
	in        ResolveInput
}

func (r *resolver) errorf(path, format string, args ...any) {
	r.problems = append(r.problems, spec.Problem{Path: path, Message: fmt.Sprintf(format, args...)})
}

func (r *resolver) service(name string, m spec.Service, k Service) ResolvedService {
	p := "services." + name
	out := ResolvedService{Name: name, Model: m, Settings: k, Namespace: r.serviceNamespace(k.Namespace)}
	if r.ns != "" && len(content.IsDNS1123Label(out.Namespace)) > 0 {
		r.errorf(
			p+".kubernetes.namespace",
			"the namespace %q is longer than 63 characters: shorten the environment's name or the service's namespace",
			out.Namespace,
		)
	}
	if k.Leases.Grants() {
		out.LeaseNamespace = out.Namespace
		if k.Leases.Namespace != "" {
			out.LeaseNamespace = r.serviceNamespace(k.Leases.Namespace)
		}
		if r.ns != "" && len(content.IsDNS1123Label(out.LeaseNamespace)) > 0 {
			r.errorf(p+".kubernetes.leases.namespace", "the namespace %q is longer than 63 characters", out.LeaseNamespace)
		}
	}
	if len(m.Environment) > 0 {
		out.Environment = make(map[string]string, len(m.Environment))
		for key, v := range m.Environment {
			out.Environment[key] = expandTokens(v, r.id.Name, r.values)
		}
	}
	out.Init = r.containers(k.Init)
	out.Sidecars = r.containers(k.Sidecars)
	out.Ports = r.ports(name, m.Ports)
	out.Expose = r.expose(p, k.Expose)
	if k.NodeGroup != "" {
		g, ok := r.in.Capabilities.NodeGroup(k.NodeGroup)
		if !ok {
			r.errorf(p+".kubernetes.nodeGroup", "the cluster offers no node group %q", k.NodeGroup)
		} else {
			out.NodeGroup = &g
		}
	}
	return out
}

// containers copies init or sidecar containers with their environment
// tokens expanded, leaving the loaded settings as they were.
func (r *resolver) containers(in []Container) []Container {
	if len(in) == 0 {
		return nil
	}
	out := make([]Container, 0, len(in))
	for _, c := range in {
		c.Entrypoint, c.Command, c.Ports = slices.Clone(c.Entrypoint), slices.Clone(c.Command), slices.Clone(c.Ports)
		c.Files = slices.Clone(c.Files)
		if c.Environment != nil {
			env := make(map[string]string, len(c.Environment))
			for k, v := range c.Environment {
				env[k] = expandTokens(v, r.id.Name, r.values)
			}
			c.Environment = env
		}
		out = append(out, c)
	}
	return out
}

// ports pairs each port with its assigned host port.
func (r *resolver) ports(name string, ports []spec.Port) []ResolvedPort {
	out := make([]ResolvedPort, 0, len(ports))
	for i, port := range ports {
		rp := ResolvedPort{Key: PortKey(port), Port: port}
		if r.in.Ports != nil {
			if h, ok := r.in.Ports.HostPort(name, rp.Key); ok {
				rp.Host = h
			}
		}
		pp := fmt.Sprintf("services.%s.ports[%d]", name, i)
		switch {
		case rp.Host < 0 || rp.Host > 65535:
			r.errorf(pp, "host port %d is out of range", rp.Host)
		case port.Host != 0 && rp.Host == 0:
			r.errorf(pp, "host port %d was asked for but not assigned", port.Host)
		}
		out = append(out, rp)
	}
	return out
}

// expose expands the hosts of a service's routes, on a cluster that serves
// Ingress.
func (r *resolver) expose(p string, routes []Expose) []Expose {
	if len(routes) == 0 {
		return nil
	}
	if !r.in.Capabilities.ServesIngress() {
		r.errorf(p+".kubernetes.expose", "the cluster serves no Ingress")
	}
	out := make([]Expose, 0, len(routes))
	for i, e := range routes {
		e.Host = expandTokens(e.Host, r.id.Name, r.values)
		if errs := content.IsDNS1123Subdomain(e.Host); len(errs) > 0 {
			r.errorf(fmt.Sprintf("%s.kubernetes.expose[%d].host", p, i), "%q is not a DNS name", e.Host)
		}
		out = append(out, e)
	}
	return out
}

// levels returns each service's dependency level. A cycle, which loading
// refuses, is reported rather than followed; ok is false then.
func (r *resolver) levels(m *spec.Stack) (levels map[string]int, ok bool) {
	levels = map[string]int{}
	const visiting = -1
	ok = true
	var visit func(name string) int
	visit = func(name string) int {
		if l, seen := levels[name]; seen {
			if l == visiting {
				ok = false
				return 0
			}
			return l
		}
		levels[name] = visiting
		level := 0
		svc := m.Services[name]
		for _, dep := range slices.Sorted(maps.Keys(svc.DependsOn)) {
			if _, exists := m.Services[dep]; exists {
				level = max(level, visit(dep)+1)
			}
		}
		levels[name] = level
		return level
	}
	for _, name := range slices.Sorted(maps.Keys(m.Services)) {
		visit(name)
	}
	if !ok {
		r.errorf("services", "the services depend on each other in a cycle")
	}
	return levels, ok
}

func group(levels map[string]int) [][]string {
	var out [][]string
	for _, name := range slices.Sorted(maps.Keys(levels)) {
		l := levels[name]
		for len(out) <= l {
			out = append(out, nil)
		}
		out[l] = append(out[l], name)
	}
	return out
}

// serviceNamespace places a service's namespace. With a control plane of
// its own the environment has the whole cluster, so a namespace is used as
// written; on a shared cluster it is prefixed with the environment's own
// namespace, so two environments never meet in one. No namespace is the
// environment's own.
func (r *resolver) serviceNamespace(ns string) string {
	switch {
	case ns == "":
		return r.ns
	case r.isolation == IsolationDedicated:
		return ns
	default:
		return r.ns + "-" + ns
	}
}

// ServiceNamespace is the namespace the named service's objects go in. It
// is the environment's namespace for a service that names none, or one
// that is not in the stack.
func (s *Spec) ServiceNamespace(name string) string {
	if svc, ok := s.Services[name]; ok && svc.Namespace != "" {
		return svc.Namespace
	}
	return s.Namespace
}

// Namespaces are every namespace the environment uses: its own first, then
// the others its services and their lease grants name, sorted.
func (s *Spec) Namespaces() []string {
	seen := map[string]bool{s.Namespace: true}
	var more []string
	for _, svc := range s.Services {
		for _, ns := range []string{svc.Namespace, svc.LeaseNamespace} {
			if ns != "" && !seen[ns] {
				seen[ns] = true
				more = append(more, ns)
			}
		}
	}
	slices.Sort(more)
	return append([]string{s.Namespace}, more...)
}
