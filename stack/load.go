// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	spec "github.com/blairham/stack-spec/stack"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/api/validate/content"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/blairham/k8s-rigging/identity"
)

// LoadOptions say where a stack is and who loads it.
type LoadOptions struct {
	// Root is the project directory; every path in the stack is relative to
	// it and cannot leave it.
	Root fs.FS
	// Identity reserves its own label and annotation keys: a stack may not
	// set them on a pod. The zero value means [identity.Default].
	Identity identity.Identity
	// Files are merged in order, as stack-spec's Load documents. Empty means
	// stack.yaml, then stack.local.yaml when it exists.
	Files []string
	// Extensions decode the settings of the extensions the stack may use,
	// by name. A stack that names any other extension is refused.
	Extensions map[string]ExtensionDecoder
}

// Load reads the stack's files with stack-spec, validates the model, and
// decodes and validates the kubernetes blocks. Every problem is returned in
// one *spec.ValidationError (from github.com/blairham/stack-spec/stack),
// sorted by file, line, column and path.
func Load(ctx context.Context, opts LoadOptions) (*Stack, error) {
	m, err := spec.Load(ctx, spec.LoadOptions{Root: opts.Root, Files: opts.Files})
	if err != nil {
		return nil, err
	}
	return FromModel(m, opts.Identity, opts.Extensions)
}

// FromModel validates a model that was decoded elsewhere, or built in code by
// a tool converting its own format, and decodes its kubernetes blocks. A zero
// id means [identity.Default].
func FromModel(m *spec.Stack, id identity.Identity, exts map[string]ExtensionDecoder) (*Stack, error) {
	if m == nil {
		return nil, ErrNilModel
	}
	if id == (identity.Identity{}) {
		id = identity.Default()
	}
	if err := id.Validate(); err != nil {
		return nil, err
	}
	v := &loader{id: id, exts: exts, out: &Stack{
		Extensions: map[string]any{},
		Model:      m,
		Identity:   id,
		Isolation:  IsolationShared,
		Secrets:    map[string]SecretSource{},
		Services:   map[string]Service{},
	}}
	if err := spec.Validate(m); err != nil {
		var ve *spec.ValidationError
		if !errors.As(err, &ve) {
			return nil, err
		}
		v.problems = append(v.problems, ve.Problems...)
	}
	v.stack()
	if len(v.problems) > 0 {
		return nil, v.err()
	}
	return v.out, nil
}

// Error is a constant error, so sentinel errors are immutable values.
type Error string

// Error returns the message.
func (e Error) Error() string { return string(e) }

// ErrNilModel means FromModel was given no model.
const ErrNilModel Error = "stack: nil model"

type loader struct {
	out      *Stack
	exts     map[string]ExtensionDecoder
	id       identity.Identity
	problems []spec.Problem
}

func (l *loader) err() error {
	slices.SortStableFunc(l.problems, func(a, b spec.Problem) int {
		return cmp.Or(
			cmp.Compare(a.Location.File, b.Location.File),
			cmp.Compare(a.Location.Line, b.Location.Line),
			cmp.Compare(a.Location.Column, b.Location.Column),
			cmp.Compare(a.Path, b.Path),
			cmp.Compare(a.Message, b.Message),
		)
	})
	return &spec.ValidationError{Problems: slices.Compact(l.problems)}
}

// errorf records a problem at path, located at a scalar's position in the
// file of block b, or at the block when the scalar was not written.
func errorf[T any](l *loader, b spec.Block, a at[T], path, format string, args ...any) {
	loc := b.Location()
	switch {
	case a.Set && a.Line == 0:
		// A value from the model, not the block: the model's own
		// validation locates its fields, and these are reported by path.
		loc = spec.Location{}
	case a.Set:
		loc.Line, loc.Column = a.Line, a.Column
	}
	l.problems = append(l.problems, spec.Problem{Path: path, Message: fmt.Sprintf(format, args...), Location: loc})
}

// decode reads a block strictly into out, recording its problems. It reports
// whether the block decoded cleanly.
func (l *loader) decode(b spec.Block, out any) bool {
	err := b.Decode(out)
	if err == nil {
		return true
	}
	var ve *spec.ValidationError
	if errors.As(err, &ve) {
		l.problems = append(l.problems, ve.Problems...)
	} else {
		l.problems = append(l.problems, spec.Problem{Message: err.Error(), Location: b.Location()})
	}
	return false
}

// refuse records every engine block this engine does not honor.
func (l *loader) refuse(prefix string, blocks map[spec.BlockKind]spec.Block) {
	for _, k := range slices.Sorted(maps.Keys(blocks)) {
		if k != spec.Kubernetes {
			l.problems = append(l.problems, spec.Problem{
				Path:     join(prefix, string(k)),
				Message:  fmt.Sprintf("k8s-rigging does not honor the %s block", k),
				Location: blocks[k].Location(),
			})
		}
	}
}

func join(prefix, key string) string {
	if prefix == "" {
		return key
	}
	return prefix + "." + key
}

func (l *loader) stack() {
	m := l.out.Model
	l.refuse("", m.Blocks)
	if b, ok := m.Blocks[spec.Kubernetes]; ok {
		var f fileStack
		if l.decode(b, &f) {
			l.stackBlock(b, f)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(m.Services)) {
		svc := m.Services[name]
		prefix := "services." + name
		l.refuse(prefix, svc.Blocks)
		out := Service{Kind: Deployment}
		var f fileService
		b, ok := svc.Blocks[spec.Kubernetes]
		if !ok || l.decode(b, &f) {
			l.adoptModel(b, prefix, svc, &f)
			out = l.service(b, prefix+".kubernetes", svc, f)
		}
		if out.Kind == Deployment && svc.Replicas != nil && *svc.Replicas > 1 && slices.ContainsFunc(
			svc.Volumes,
			func(v spec.Volume) bool { return v.Type == spec.VolumeNamed && v.Source != "" },
		) {
			// A Deployment's pods share one ReadWriteOnce claim, so a second
			// replica scheduled on another node never starts.
			l.problems = append(l.problems, spec.Problem{
				Path: prefix + ".replicas",
				Message: fmt.Sprintf("%d replicas would share one ReadWriteOnce volume: "+
					"use kubernetes.kind: StatefulSet, which gives each replica its own", *svc.Replicas),
			})
		}
		l.out.Services[name] = out
	}
	l.crossService()
}

func (l *loader) stackBlock(b spec.Block, f fileStack) {
	l.extensions(b, f.Extensions)
	switch iso := Isolation(f.Isolation.V); iso {
	case "", IsolationShared, IsolationDedicated:
		if iso != "" {
			l.out.Isolation = iso
		}
	default:
		errorf(l, b, f.Isolation, "kubernetes.isolation", "%q is not an isolation level: use %q or %q",
			iso, IsolationShared, IsolationDedicated)
	}
	for _, name := range slices.Sorted(maps.Keys(f.Secrets)) {
		p := "kubernetes.secrets." + name
		if errs := content.IsDNS1123Subdomain(name); len(errs) > 0 {
			errorf(l, b, at[string]{}, p, "%q is not a valid secret name: %s", name, strings.Join(errs, "; "))
		}
		if src, ok := l.secret(b, p, f.Secrets[name]); ok {
			l.out.Secrets[name] = src
		}
	}
}

func (l *loader) secret(b spec.Block, p string, f fileSecret) (SecretSource, bool) {
	var out SecretSource
	n := 0
	if f.Generate != nil {
		n++
		g := &Generate{Length: DefaultGenerateLength}
		if f.Generate.Length.Set {
			g.Length = f.Generate.Length.V
			if g.Length < 16 || g.Length > 4096 {
				errorf(l, b, f.Generate.Length, p+".generate.length", "must be between 16 and 4096")
			}
		}
		out.Generate = g
	}
	if f.TLS != nil {
		n++
		out.TLS = l.tls(b, p+".tls", f.TLS)
	}
	if f.Env.Set {
		n++
		out.Env = f.Env.V
		if len(content.IsCIdentifier(out.Env)) > 0 {
			errorf(l, b, f.Env, p+".env", "%q is not a valid environment variable name", out.Env)
		}
	}
	if n != 1 {
		errorf(l, b, f.Env, p, "set exactly one of generate, tls and env")
		return out, false
	}
	return out, true
}

func (l *loader) tls(b spec.Block, p string, f *fileTLS) *TLS {
	t := &TLS{CommonName: f.CommonName.V, Validity: DefaultTLSValidity}
	if len(f.Hosts) == 0 {
		errorf(l, b, f.CommonName, p+".hosts", "a certificate needs at least one host")
	}
	for i, h := range f.Hosts {
		host := strings.TrimPrefix(h.V, "*.")
		if errs := content.IsDNS1123Subdomain(host); len(errs) > 0 {
			errorf(l, b, h, fmt.Sprintf("%s.hosts[%d]", p, i), "%q is not a DNS name", h.V)
		}
		t.Hosts = append(t.Hosts, h.V)
	}
	if f.Validity.Set {
		d, err := time.ParseDuration(f.Validity.V)
		switch {
		case err != nil:
			errorf(l, b, f.Validity, p+".validity", "must be a duration such as \"2160h\"")
		case d < time.Hour:
			errorf(l, b, f.Validity, p+".validity", "must be at least one hour")
		default:
			t.Validity = d
		}
	}
	return t
}

func (l *loader) service(b spec.Block, p string, svc spec.Service, f fileService) Service {
	out := Service{Kind: Deployment, NodeGroup: f.NodeGroup.V}
	switch k := WorkloadKind(f.Kind.V); k {
	case "":
	case Deployment, StatefulSet, Job:
		out.Kind = k
	default:
		errorf(l, b, f.Kind, p+".kind", "%q is not a workload kind: use %s, %s or %s", k, Deployment, StatefulSet, Job)
	}
	switch st := Strategy(f.Strategy.V); {
	case !f.Strategy.Set:
	case st != RollingUpdate && st != Recreate:
		errorf(l, b, f.Strategy, p+".strategy", "%q is not a strategy: use %s or %s", st, RollingUpdate, Recreate)
	case out.Kind != Deployment:
		errorf(l, b, f.Strategy, p+".strategy", "only a Deployment has a strategy, and this service is a %s", out.Kind)
	default:
		out.Strategy = st
	}
	if e := f.Ephemeral; e != nil {
		out.EphemeralStorage = &EphemeralStorage{}
		for _, q := range []struct {
			field *resource.Quantity
			name  string
			v     at[string]
		}{
			{v: e.Request, name: "request", field: &out.EphemeralStorage.Request},
			{v: e.Limit, name: "limit", field: &out.EphemeralStorage.Limit},
		} {
			if !q.v.Set {
				continue
			}
			v, err := resource.ParseQuantity(q.v.V)
			if err != nil || v.Sign() <= 0 {
				errorf(l, b, q.v, p+".ephemeralStorage."+q.name, "%q is not a positive quantity", q.v.V)
				continue
			}
			*q.field = v
		}
		if r, lim := out.EphemeralStorage.Request, out.EphemeralStorage.Limit; !r.IsZero() && !lim.IsZero() &&
			r.Cmp(lim) > 0 {
			errorf(l, b, e.Request, p+".ephemeralStorage.request", "is more than the limit")
		}
	}
	if f.FSGroup.Set {
		if g := f.FSGroup.V; g < 0 || g > math.MaxInt32 {
			errorf(l, b, f.FSGroup, f.path(p, keyFSGroup), "must be a group ID between 0 and %d", math.MaxInt32)
		} else {
			out.FSGroup = &g
		}
	}
	if out.NodeGroup != "" && len(content.IsDNS1123Label(out.NodeGroup)) > 0 {
		errorf(l, b, f.NodeGroup, p+".nodeGroup", "%q is not a valid node group name", out.NodeGroup)
	}
	out.PodLabels = l.metadata(b, p+".podLabels", f.PodLabels, true)
	out.PodAnnotations = l.metadata(b, p+".podAnnotations", f.PodAnnotations, false)
	out.Storage = l.storage(b, p+".storage", svc, f.Storage)
	out.Job = l.job(b, p+".job", out.Kind, f)
	if out.Kind == Job {
		if svc.Replicas != nil && *svc.Replicas != 1 {
			errorf(l, b, f.Kind, p+".kind", "a Job runs once: replicas must be 1 or unset")
		}
		if svc.Readiness != nil {
			errorf(l, b, f.Kind, p+".kind", "a Job has no readiness: wait for it with the \"completed\" condition")
		}
		if len(f.Expose) > 0 {
			errorf(l, b, f.Expose[0].Port, p+".expose", "a Job cannot be exposed")
		}
	}
	for i, e := range f.Expose {
		out.Expose = append(out.Expose, l.expose(b, fmt.Sprintf("%s.expose[%d]", p, i), svc, e))
	}
	out.PodFields = l.podFields(b, p+".podFields", svc, f.PodFields)
	out.Annotations = l.metadata(b, p+".annotations", f.Annotations, false)
	out.ContainerName = f.ContainerName.V
	if f.ContainerName.Set && len(content.IsDNS1123Label(out.ContainerName)) > 0 {
		errorf(l, b, f.ContainerName, p+".containerName", "%q is not a valid container name", out.ContainerName)
	}
	out.Namespace = l.namespace(b, p+".namespace", f.Namespace)
	out.Leases = l.leases(b, p+".leases", f.Leases)
	out.RelaxedSecurity = f.RelaxedSecurity.V
	out.ServiceAccountToken = f.APIToken.V
	if out.Leases.Grants() && strings.TrimSuffix(strings.TrimPrefix(p, "services."), ".kubernetes") == "default" {
		errorf(
			l,
			b,
			f.Leases.Read,
			p+".leases",
			"a service named default cannot be granted Leases: its ServiceAccount would be the one every pod in the namespace runs as",
		)
	}
	for _, o := range []struct {
		into *bool
		key  string
		v    at[bool]
	}{{v: f.Headless, key: "headless", into: &out.Headless}, {v: f.PublishNotReady, key: "publishNotReady", into: &out.PublishNotReady}} {
		switch {
		case !o.v.Set:
		case out.Kind == StatefulSet && !o.v.V:
			errorf(l, b, o.v, p+"."+o.key, "a StatefulSet's Service is always headless and routes to pods before they are ready")
		default:
			*o.into = o.v.V
		}
	}
	fc := &fileCheck{l: l, b: b, svcPath: f.path(p, keyFiles), svc: svc}
	out.Files = fc.list(f.path(p, keyFiles), f.Files)
	pod := &podNames{
		files: fc,
		containers: map[string]bool{
			cmp.Or(out.ContainerName, strings.TrimSuffix(strings.TrimPrefix(p, "services."), ".kubernetes")): true,
		},
		ports:   slices.Clone(svc.Ports),
		service: svc.Ports,
		fields:  out.PodFields,
	}
	for i, c := range f.Init {
		out.Init = append(out.Init, l.container(b, fmt.Sprintf("%s[%d]", f.path(p, keyInit), i), c, pod, false))
	}
	for i, c := range f.Sidecars {
		out.Sidecars = append(out.Sidecars, l.container(b, fmt.Sprintf("%s[%d]", f.path(p, keySidecars), i), c, pod, true))
	}
	if out.Kind == Job && len(f.Sidecars) > 0 {
		errorf(l, b, f.Sidecars[0].Name, f.path(p, keySidecars),
			"a Job cannot have sidecars: a sidecar never exits, so the Job would never complete")
	}
	l.sharedStorage(b, p, f, out.Sidecars)
	fc.checkSize()
	return out
}

// podNames are the container names and ports already used in one pod,
// starting with the service's own.
type podNames struct {
	containers map[string]bool
	fields     map[string]PodField
	files      *fileCheck
	ports      []spec.Port // every port in the pod, the service's first
	service    []spec.Port // the service's own ports
}

// container checks an init or sidecar container. Only a sidecar may have
// ports or readiness: an init container runs to completion first.
func (l *loader) container(b spec.Block, p string, f fileContainer, pod *podNames, sidecar bool) Container {
	names := pod.containers
	out := Container{
		Name:           f.Name.V,
		Image:          f.Image.V,
		Entrypoint:     f.Entrypoint,
		Command:        f.Command,
		OwnEnvironment: f.Inherit.Set && !f.Inherit.V,
		SharedStorage:  f.Shared.V,
	}
	if f.Shared.Set && !sidecar {
		errorf(
			l,
			b,
			f.Shared,
			p+".sharedStorage",
			"an init container mounts every volume already: sharedStorage is for a sidecar",
		)
	}
	switch {
	case !f.Name.Set:
		errorf(l, b, f.Name, p+".name", "a name is required")
	case len(content.IsDNS1123Label(out.Name)) > 0:
		errorf(l, b, f.Name, p+".name", "%q is not a valid container name", out.Name)
	case names[out.Name]:
		errorf(l, b, f.Name, p+".name", "the pod already has a container named %q", out.Name)
	default:
		names[out.Name] = true
	}
	if f.Image.Set && strings.TrimSpace(out.Image) == "" {
		errorf(l, b, f.Image, p+".image", "an image must not be empty: leave it out to run the service's image")
	}
	out.Environment = l.containerEnvironment(b, p, f.Environment, pod)
	if !sidecar {
		if len(f.Ports) > 0 {
			errorf(l, b, f.Ports[0].Container, p+".ports", "an init container runs to completion: it has no ports")
		}
		if f.Readiness != nil {
			errorf(l, b, f.Name, p+".readiness", "an init container runs to completion: it has no readiness")
		}
	}
	out.Files = pod.files.list(p+".files", f.Files)
	out.Ports = l.containerPorts(b, p, f.Ports, pod)
	out.Readiness = l.readiness(b, p+".readiness", f.Readiness)
	if r := f.Resources; r != nil {
		out.Resources = &spec.Resources{
			CPURequest: r.CPURequest.V, CPULimit: r.CPULimit.V,
			MemoryRequest: r.MemoryRequest.V, MemoryLimit: r.MemoryLimit.V,
		}
	}
	l.modelChecks(b, p, f.Name, out)
	return out
}

// containerPorts checks a sidecar's ports against every port already in
// the pod: two containers of one pod cannot listen on one port, and the
// Service publishes them all under their names.
// containerEnvironment checks an init or sidecar container's environment.
func (l *loader) containerEnvironment(
	b spec.Block,
	p string,
	in map[string]at[string],
	pod *podNames,
) map[string]string {
	var env map[string]string
	for _, k := range slices.Sorted(maps.Keys(in)) {
		v := in[k]
		kp := p + ".environment." + k
		if len(content.IsCIdentifier(k)) > 0 {
			errorf(l, b, v, kp, "%q is not a valid environment variable name", k)
		}
		if _, ok := pod.fields[k]; ok {
			errorf(l, b, v, kp, "%q is set from the pod's fields: it cannot also be set here", k)
		}
		for _, msg := range tokenProblems(v.V, l.id.Name) {
			errorf(l, b, v, kp, "%s", msg)
		}
		if env == nil {
			env = map[string]string{}
		}
		env[k] = v.V
	}
	return env
}

func (l *loader) containerPorts(b spec.Block, p string, in []filePort, pod *podNames) []spec.Port {
	out := make([]spec.Port, 0, len(in))
	for i, f := range in {
		pp := fmt.Sprintf("%s.ports[%d]", p, i)
		port := spec.Port{Name: f.Name.V, Container: f.Container.V, Protocol: spec.TCP}
		if i := slices.IndexFunc(pod.service, func(sp spec.Port) bool { return sp.Container == port.Container }); i >= 0 {
			// A proxy in front of the service serves the service's own port,
			// which the Service already publishes.
			if own := pod.service[i].Name; port.Name != own && port.Name != "" {
				errorf(l, b, f.Name, pp+".name", "port %d is the service's port %q: give it that name or none",
					port.Container, own)
			}
			port.Name = pod.service[i].Name
			out = append(out, port)
			continue
		}
		switch {
		case !f.Container.Set || port.Container < 1 || port.Container > 65535:
			errorf(l, b, f.Container, pp+".container", "a port between 1 and 65535 is required")
			continue
		case port.Name != "" && len(validation.IsValidPortName(port.Name)) > 0:
			errorf(l, b, f.Name, pp+".name", "%q is not a valid port name", port.Name)
		case hasPort(pod.ports, strconv.Itoa(port.Container)):
			errorf(l, b, f.Container, pp+".container", "another sidecar already listens on port %d", port.Container)
		case port.Name != "" && hasPort(pod.ports, port.Name):
			errorf(l, b, f.Name, pp+".name", "the pod already has a port named %q", port.Name)
		}
		pod.ports = append(pod.ports, port)
		out = append(out, port)
	}
	return out
}

// readiness turns a sidecar's readiness into the model's type.
func (l *loader) readiness(b spec.Block, p string, f *fileReadiness) *spec.Readiness {
	if f == nil {
		return nil
	}
	out := &spec.Readiness{Exec: f.Exec, Retries: f.Retries.V}
	if f.HTTP != nil {
		out.HTTP = &spec.HTTPProbe{Port: f.HTTP.Port.V, Path: f.HTTP.Path.V}
	}
	if f.TCP != nil {
		out.TCP = &spec.TCPProbe{Port: f.TCP.Port.V}
	}
	for _, d := range []struct {
		out  *time.Duration
		name string
		in   at[string]
	}{
		{name: "interval", in: f.Interval, out: &out.Interval},
		{name: "timeout", in: f.Timeout, out: &out.Timeout},
		{name: "startPeriod", in: f.StartPeriod, out: &out.StartPeriod},
	} {
		if !d.in.Set {
			continue
		}
		v, err := time.ParseDuration(d.in.V)
		if err != nil {
			errorf(l, b, d.in, p+"."+d.name, "%q is not a duration such as \"5s\"", d.in.V)
			continue
		}
		*d.out = v
	}
	return out
}

// modelChecks checks a container's readiness and resources with the
// model's own rules, so they read exactly as a service's do: it validates
// a one-service model holding them and the container's ports.
func (l *loader) modelChecks(b spec.Block, p string, name at[string], c Container) {
	if c.Readiness == nil && c.Resources == nil {
		return
	}
	const probe = "container"
	m := &spec.Stack{Services: map[string]spec.Service{probe: {
		Image: "check", Ports: c.Ports, Readiness: c.Readiness, Resources: c.Resources,
	}}}
	var verr *spec.ValidationError
	if err := spec.Validate(m); !errors.As(err, &verr) {
		return
	}
	for _, pr := range verr.Problems {
		rest, ok := strings.CutPrefix(pr.Path, "services."+probe+".")
		if !ok || (!strings.HasPrefix(rest, "readiness") && !strings.HasPrefix(rest, "resources")) {
			continue
		}
		errorf(l, b, name, p+"."+rest, "%s", pr.Message)
	}
}

// list checks files written into the pod, by the service or by one of its
// containers. All of a pod's files share one ConfigMap, so a path or key is
// refused if any of them already uses it.
func (c *fileCheck) list(p string, in []fileFile) []File {
	if len(in) == 0 {
		return nil
	}
	if c.taken == nil {
		c.taken, c.keys, c.first = c.l.mounted(c.svcPath, c.svc), map[string]string{}, in[0].Path
	}
	out := make([]File, 0, len(in))
	for i, f := range in {
		file := c.file(fmt.Sprintf("%s[%d]", p, i), f)
		c.size += len(file.Content)
		out = append(out, file)
	}
	return out
}

// checkSize refuses files that together do not fit in one ConfigMap.
func (c *fileCheck) checkSize() {
	if c.size > MaxFilesSize {
		errorf(c.l, c.b, c.first, c.svcPath, "the files hold %d bytes together, more than %d", c.size, MaxFilesSize)
	}
}

// mounted maps each container path the service's volumes and secret files
// mount to what mounts it, and refuses a named volume called FilesVolume.
func (l *loader) mounted(p string, svc spec.Service) map[string]string {
	taken := map[string]string{}
	for i, v := range svc.Volumes {
		taken[v.Target] = "a volume"
		if v.Type == spec.VolumeNamed && v.Source == FilesVolume {
			l.problems = append(l.problems, spec.Problem{
				Path:    fmt.Sprintf("%s.volumes[%d].source", strings.TrimSuffix(p, ".kubernetes.files"), i),
				Message: fmt.Sprintf("%q names the volume that holds the service's files: choose another name", FilesVolume),
			})
		}
	}
	for _, ref := range svc.Secrets {
		if ref.File != "" {
			taken[ref.File] = "a secret file"
		}
	}
	return taken
}

// fileCheck checks the files of one service's pod in turn.
type fileCheck struct {
	l       *loader
	taken   map[string]string // container path -> what mounts it
	keys    map[string]string // ConfigMap key -> path
	svcPath string
	svc     spec.Service
	first   at[string] // the first file's path, where a size problem is reported
	b       spec.Block
	size    int
}

func (c *fileCheck) file(fp string, f fileFile) File {
	l, b := c.l, c.b
	file := File{Path: f.Path.V, Content: f.Content.V}
	key := FileKey(file.Path)
	switch {
	case !f.Path.Set:
		errorf(l, b, f.Path, fp+".path", "a path is required")
	case !path.IsAbs(file.Path) || path.Clean(file.Path) != file.Path || file.Path == "/":
		errorf(l, b, f.Path, fp+".path", "%q must be a clean absolute path to a file", file.Path)
	case c.taken[file.Path] != "":
		errorf(l, b, f.Path, fp+".path", "%s is already mounted at %q", c.taken[file.Path], file.Path)
	case len(validation.IsConfigMapKey(key)) > 0:
		errorf(l, b, f.Path, fp+".path", "%q cannot be written: use only letters, digits, '-', '_', '.' and '/'", file.Path)
	case c.keys[key] != "":
		errorf(l, b, f.Path, fp+".path",
			"%q and %q cannot both be written: their names in the cluster collide", c.keys[key], file.Path)
	default:
		c.taken[file.Path] = "a file"
		c.keys[key] = file.Path
	}
	if f.Mode.Set {
		if m := f.Mode.V; m < 0 || m > 0o777 {
			errorf(l, b, f.Mode, fp+".mode", "must be permission bits between 0 and 0777")
		} else {
			m32 := int32(m) //nolint:gosec // bounded just above
			file.Mode = &m32
		}
	}
	return file
}

// FilesVolume is the pod volume that holds a service's files. A named
// volume may not use the name.
const FilesVolume = "files"

// FileKey is the name a file's content is held under in its ConfigMap: the
// path without its leading slash, with every other slash an underscore.
func FileKey(p string) string {
	return strings.ReplaceAll(strings.TrimPrefix(p, "/"), "/", "_")
}

// metadata checks pod label or annotation keys and values, and refuses keys
// the identity reserves.
func (l *loader) podFields(b spec.Block, p string, svc spec.Service, in map[string]at[string]) map[string]PodField {
	if len(in) == 0 {
		return nil
	}
	out := map[string]PodField{}
	for _, k := range slices.Sorted(maps.Keys(in)) {
		v := in[k]
		kp := p + "." + k
		if len(content.IsCIdentifier(k)) > 0 {
			errorf(l, b, v, kp, "%q is not a valid environment variable name", k)
		}
		if _, ok := svc.Environment[k]; ok {
			errorf(l, b, v, kp, "%q is set in the service's environment too: set it in one place", k)
		}
		if _, ok := svc.Secrets[k]; ok {
			errorf(l, b, v, kp, "%q is a secret of the service too: set it in one place", k)
		}
		f := PodField(v.V)
		if !slices.Contains(PodFieldNames(), f) {
			names := make([]string, 0, len(PodFieldNames()))
			for _, n := range PodFieldNames() {
				names = append(names, string(n))
			}
			errorf(l, b, v, kp, "%q is not a pod field: use one of %s", v.V, strings.Join(names, ", "))
			continue
		}
		out[k] = f
	}
	return out
}

func (l *loader) metadata(b spec.Block, p string, in map[string]at[string], label bool) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := map[string]string{}
	for _, k := range slices.Sorted(maps.Keys(in)) {
		v := in[k]
		kp := p + "." + k
		if errs := content.IsLabelKey(k); len(errs) > 0 {
			errorf(l, b, v, kp, "%q is not a valid key: %s", k, strings.Join(errs, "; "))
		}
		if l.reserved(k) {
			errorf(l, b, v, kp, "%q is reserved for k8s-rigging's own use", k)
		}
		if label {
			if errs := content.IsLabelValue(v.V); len(errs) > 0 {
				errorf(l, b, v, kp, "%q is not a valid label value: %s", v.V, strings.Join(errs, "; "))
			}
		}
		out[k] = v.V
	}
	return out
}

func (l *loader) reserved(key string) bool {
	prefix, _, ok := strings.Cut(key, "/")
	if !ok {
		return false
	}
	return prefix == l.id.Domain || strings.HasSuffix(prefix, "."+l.id.Domain) ||
		key == identity.ManagedByLabel || key == identity.PartOfLabel ||
		prefix == "applyset.kubernetes.io"
}

func (l *loader) storage(b spec.Block, p string, svc spec.Service, f *fileStorage) *Storage {
	if f == nil {
		return nil
	}
	if !slices.ContainsFunc(
		svc.Volumes,
		func(v spec.Volume) bool { return v.Type == spec.VolumeNamed && v.Source != "" },
	) {
		errorf(l, b, f.Size, p, "the service has no named volume to size")
	}
	out := &Storage{Class: f.Class.V}
	if f.Class.Set && len(content.IsDNS1123Subdomain(f.Class.V)) > 0 {
		errorf(l, b, f.Class, p+".class", "%q is not a valid StorageClass name", f.Class.V)
	}
	if !f.Size.Set {
		errorf(l, b, f.Size, p+".size", "a size is required, such as \"5Gi\"")
		return out
	}
	q, err := resource.ParseQuantity(f.Size.V)
	switch {
	case err != nil:
		errorf(l, b, f.Size, p+".size", "%q is not a quantity such as \"5Gi\"", f.Size.V)
	case q.Sign() <= 0:
		errorf(l, b, f.Size, p+".size", "must be more than zero")
	default:
		out.Size = q
	}
	return out
}

func (l *loader) job(b spec.Block, p string, kind WorkloadKind, f fileService) *JobSettings {
	if kind != Job {
		if f.Job != nil {
			errorf(l, b, f.Kind, p, "job settings need kind: Job")
		}
		return nil
	}
	out := &JobSettings{}
	if f.Job == nil {
		return out
	}
	if f.Job.BackoffLimit.Set {
		n := f.Job.BackoffLimit.V
		if n < 0 || n > 100 {
			errorf(l, b, f.Job.BackoffLimit, p+".backoffLimit", "must be between 0 and 100")
		} else {
			n32 := int32(n) //nolint:gosec // bounded just above
			out.BackoffLimit = &n32
		}
	}
	if f.Job.TTLAfterFinished.Set {
		d, err := time.ParseDuration(f.Job.TTLAfterFinished.V)
		if err != nil || d < MinJobTTL || d%time.Second != 0 {
			errorf(l, b, f.Job.TTLAfterFinished, p+".ttlAfterFinished",
				"must be a whole number of seconds, at least %s, such as \"10m\"", MinJobTTL)
		} else {
			out.TTLAfterFinished = d
		}
	}
	if f.Job.ActiveDeadline.Set {
		d, err := time.ParseDuration(f.Job.ActiveDeadline.V)
		if err != nil || d < time.Second {
			errorf(l, b, f.Job.ActiveDeadline, p+".activeDeadline", "must be a duration of at least one second, such as \"10m\"")
		} else {
			out.ActiveDeadline = d
		}
	}
	return out
}

func (l *loader) expose(b spec.Block, p string, svc spec.Service, f fileExpose) Expose {
	out := Expose{Port: f.Port.V, Host: f.Host.V, Path: f.Path.V}
	if !f.Port.Set {
		errorf(l, b, f.Port, p+".port", "a port is required")
	} else if !hasPort(svc.Ports, out.Port) {
		errorf(l, b, f.Port, p+".port", "%q is not one of the service's ports", out.Port)
	}
	if !f.Host.Set {
		errorf(l, b, f.Host, p+".host", "a host is required")
	} else {
		l.tokens(b, f.Host, p+".host")
		if errs := content.IsDNS1123Subdomain(placeholders(out.Host)); len(errs) > 0 {
			errorf(l, b, f.Host, p+".host", "%q is not a DNS name", out.Host)
		}
	}
	if out.Path == "" {
		out.Path = "/"
	} else if !strings.HasPrefix(out.Path, "/") || strings.ContainsAny(out.Path, " \t\n?#") {
		errorf(l, b, f.Path, p+".path", "%q must be a URL path starting with '/'", out.Path)
	}
	return out
}

func hasPort(ports []spec.Port, ref string) bool {
	n, err := strconv.Atoi(ref)
	return slices.ContainsFunc(ports, func(p spec.Port) bool {
		return (p.Name != "" && p.Name == ref) || (err == nil && p.Container == n)
	})
}

// crossService checks what spans services: secret references against their
// sources, "completed" dependencies against Jobs, and two services exposed
// at the same host and path.
func (l *loader) crossService() {
	m := l.out.Model
	routes := map[string]string{} // host+path -> service
	for _, name := range slices.Sorted(maps.Keys(m.Services)) {
		svc := m.Services[name]
		p := "services." + name
		kb := svc.Blocks[spec.Kubernetes]
		for _, env := range slices.Sorted(maps.Keys(svc.Secrets)) {
			l.secretRef(p+".secrets."+env, svc.Secrets[env])
		}
		for _, k := range slices.Sorted(maps.Keys(svc.Environment)) {
			for _, msg := range tokenProblems(svc.Environment[k], l.id.Name) {
				l.problems = append(l.problems, spec.Problem{Path: p + ".environment." + k, Message: msg})
			}
		}
		for _, dep := range slices.Sorted(maps.Keys(svc.DependsOn)) {
			target, ok := l.out.Services[dep]
			if !ok {
				continue // stack-spec reports the unknown service
			}
			if c := svc.DependsOn[dep].Condition; c == spec.Completed && target.Kind != Job {
				l.problems = append(l.problems, spec.Problem{
					Path:    p + ".dependsOn." + dep,
					Message: fmt.Sprintf("only a Job completes, and %q is a %s", dep, target.Kind),
				})
			} else if c == spec.Ready && target.Kind == Job {
				l.problems = append(l.problems, spec.Problem{
					Path:    p + ".dependsOn." + dep,
					Message: fmt.Sprintf("%q is a Job, which is never ready: wait for it with \"completed\"", dep),
				})
			}
		}
		for i, e := range l.out.Services[name].Expose {
			route := e.Host + e.Path
			if other, ok := routes[route]; ok {
				l.problems = append(l.problems, spec.Problem{
					Path:     fmt.Sprintf("%s.kubernetes.expose[%d]", p, i),
					Message:  fmt.Sprintf("%s is already exposed by %q", route, other),
					Location: kb.Location(),
				})
				continue
			}
			routes[route] = name
		}
	}
}

// secretRef checks a reference to a secret the stack makes: the key must be
// one the secret holds, and a TLS secret used as one variable must say
// which key.
func (l *loader) secretRef(p string, ref spec.SecretRef) {
	src, ok := l.out.Secrets[ref.Ref]
	if !ok {
		return // a Secret that must already exist
	}
	keys := src.Keys()
	switch {
	case ref.Key != "" && !slices.Contains(keys, ref.Key):
		l.problems = append(l.problems, spec.Problem{
			Path:    p + ".key",
			Message: fmt.Sprintf("secret %q holds %s, not %q", ref.Ref, strings.Join(keys, ", "), ref.Key),
		})
	case ref.Key == "" && ref.File == "" && len(keys) > 1:
		l.problems = append(l.problems, spec.Problem{
			Path:    p,
			Message: fmt.Sprintf("secret %q holds %s: choose one with key", ref.Ref, strings.Join(keys, ", ")),
		})
	}
}

// namespace checks a service's namespace: a DNS label that is not one of
// the cluster's own (kube-*). Whether it fits once placed is decided at
// resolve, where the environment's namespace is known.
func (l *loader) namespace(b spec.Block, p string, v at[string]) string {
	switch {
	case !v.Set:
	case len(content.IsDNS1123Label(v.V)) > 0:
		errorf(l, b, v, p, "%q is not a valid namespace name", v.V)
	case strings.HasPrefix(v.V, "kube-"):
		errorf(l, b, v, p, "%q is one of the cluster's own namespaces", v.V)
	default:
		return v.V
	}
	return ""
}

// leases checks a service's lease grants: each held name a valid Lease name,
// listed once.
func (l *loader) leases(b spec.Block, p string, f *fileLeases) *Leases {
	if f == nil {
		return nil
	}
	out := &Leases{Read: f.Read.V, Namespace: l.namespace(b, p+".namespace", f.Namespace)}
	for i, h := range f.Hold {
		at := fmt.Sprintf("%s.hold[%d]", p, i)
		switch {
		case len(content.IsDNS1123Subdomain(h.V)) > 0:
			errorf(l, b, h, at, "%q is not a valid Lease name", h.V)
		case slices.Contains(out.Hold, h.V):
			errorf(l, b, h, at, "the Lease %q is already listed", h.V)
		default:
			out.Hold = append(out.Hold, h.V)
		}
	}
	return out
}
