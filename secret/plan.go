// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package secret

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	corev1 "k8s.io/api/core/v1"

	"github.com/blairham/k8s-rigging/identity"
	"github.com/blairham/k8s-rigging/stack"
)

// Plan decides every Secret the environment needs. It reads only through
// deps.Reader and creates nothing. Every problem is returned, joined, in a
// fixed order: a Secret the identity does not own (a [*ForeignError]), an
// env value the caller does not supply (a [*MissingEnvError]), an external
// Secret that does not exist or lacks a key (a [*MissingError]), and a
// rotation a service outside the selection would miss (a [*RotationError]).
func Plan(ctx context.Context, spec *stack.Spec, deps Deps, opts Options) (*Set, error) {
	switch {
	case spec == nil || spec.Stack == nil:
		return nil, ErrNilSpec
	case deps.Reader == nil || deps.Clock == nil || deps.Rand == nil:
		return nil, ErrMissingDeps
	}
	p := &planner{ctx: ctx, spec: spec, deps: deps, opts: opts, out: &Set{namespace: spec.Namespace}}
	p.consumers = consumers(spec)
	p.selected = map[string]bool{}
	for _, s := range opts.Selection {
		p.selected[s] = true
	}
	if err := p.authority(); err != nil {
		return nil, err
	}
	for _, name := range slices.Sorted(maps.Keys(spec.Stack.Secrets)) {
		if err := p.source(name, spec.Stack.Secrets[name]); err != nil {
			return nil, err
		}
	}
	if err := p.externals(); err != nil {
		return nil, err
	}
	if len(p.problems) > 0 {
		return nil, errors.Join(p.problems...)
	}
	slices.SortFunc(p.out.entries, func(a, b entry) int { return cmp.Compare(a.name, b.name) })
	return p.out, nil
}

type planner struct {
	ctx       context.Context //nolint:containedctx // one call's state, never stored beyond it
	spec      *stack.Spec
	out       *Set
	consumers map[string][]string // secret name -> services that use it
	selected  map[string]bool
	ca        *authority
	problems  []error
	deps      Deps
	opts      Options
}

// consumers maps each secret name to the services that use it, sorted.
// A service exposed at a host a TLS source covers uses that source too.
func consumers(spec *stack.Spec) map[string][]string {
	out := map[string][]string{}
	add := func(secret, svc string) {
		if !slices.Contains(out[secret], svc) {
			out[secret] = append(out[secret], svc)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(spec.Services)) {
		svc := spec.Services[name]
		for _, ref := range svc.Model.Secrets {
			add(ref.Ref, name)
		}
		for _, e := range svc.Expose {
			if s, ok := CoveringTLS(spec, e.Host); ok {
				add(s, name)
			}
		}
	}
	for k := range out {
		slices.Sort(out[k])
	}
	return out
}

// CoveringTLS returns the TLS source, by name, whose hosts cover host,
// exactly or by a "*." wildcard one label deep. The first by name wins.
func CoveringTLS(spec *stack.Spec, host string) (string, bool) {
	for _, name := range slices.Sorted(maps.Keys(spec.Stack.Secrets)) {
		src := spec.Stack.Secrets[name]
		if src.TLS != nil && slices.ContainsFunc(src.TLS.Hosts, func(h string) bool { return covers(h, host) }) {
			return name, true
		}
	}
	return "", false
}

func covers(pattern, host string) bool {
	if rest, ok := cutWildcard(pattern); ok {
		_, parent, found := cutFirstLabel(host)
		return found && parent == rest
	}
	return pattern == host
}

func cutWildcard(p string) (string, bool) {
	if len(p) > 2 && p[:2] == "*." {
		return p[2:], true
	}
	return "", false
}

func cutFirstLabel(h string) (first, rest string, ok bool) {
	for i := range len(h) {
		if h[i] == '.' {
			return h[:i], h[i+1:], true
		}
	}
	return "", "", false
}

func (p *planner) inSelection(svc string) bool {
	return len(p.selected) == 0 || p.selected[svc]
}

// existing reads a Secret and checks it is the identity's to change.
func (p *planner) existing(name string) (*corev1.Secret, error) {
	s, err := p.deps.Reader.Secret(p.ctx, p.spec.Namespace, name)
	if err != nil {
		return nil, fmt.Errorf("secret: reading %s/%s: %w", p.spec.Namespace, name, err)
	}
	if s != nil && !p.opts.Adopt && s.Labels[identity.ManagedByLabel] != p.spec.Identity.Name {
		p.problems = append(p.problems, &ForeignError{Namespace: p.spec.Namespace, Name: name})
	}
	return s, nil
}

// add records a managed entry, choosing the action from what exists.
func (p *planner) add(name string, kind Kind, typ corev1.SecretType, data map[string][]byte, old *corev1.Secret) {
	action := Create
	if old != nil {
		action = Replace
		if old.Type == typ && sameData(old.Data, data) {
			action = Keep
		}
	}
	p.out.entries = append(p.out.entries, entry{
		name: name, kind: kind, action: action, secretType: typ, data: data,
		fingerprint: fingerprint(p.spec.Namespace, name, data), consumers: p.consumers[name],
	})
}

func sameData(a, b map[string][]byte) bool {
	return maps.EqualFunc(a, b, bytes.Equal)
}

func (p *planner) source(name string, src stack.SecretSource) error {
	old, err := p.existing(name)
	if err != nil {
		return err
	}
	switch {
	case src.Generate != nil:
		data := map[string][]byte{}
		if old != nil {
			data["value"] = old.Data["value"]
		}
		if len(data["value"]) != src.Generate.Length {
			v, err := randomString(p.deps.Rand, src.Generate.Length)
			if err != nil {
				return err
			}
			data["value"] = v
		}
		p.add(name, KindGenerated, corev1.SecretTypeOpaque, data, old)
	case src.Env != "":
		v, ok := "", false
		if p.deps.Env != nil {
			v, ok = p.deps.Env(src.Env)
		}
		if !ok {
			p.problems = append(p.problems, &MissingEnvError{Secret: name, Variable: src.Env})
			return nil
		}
		p.add(name, KindEnv, corev1.SecretTypeOpaque, map[string][]byte{"value": []byte(v)}, old)
	case src.TLS != nil:
		return p.tls(name, src.TLS, old)
	}
	return nil
}

func (p *planner) tls(name string, src *stack.TLS, old *corev1.Secret) error {
	now := p.deps.Clock.Now()
	if old != nil && p.ca.reused && leafValid(old, p.ca, src.Hosts, now) {
		p.add(name, KindTLS, corev1.SecretTypeTLS, old.Data, old)
		return nil
	}
	if old != nil {
		p.checkRotation(name, p.consumers[name])
	}
	data, err := p.ca.issue(p.deps.Rand, src, now)
	if err != nil {
		return err
	}
	p.add(name, KindTLS, corev1.SecretTypeTLS, data, old)
	return nil
}

// checkRotation refuses rotating a secret some service outside the
// selection uses.
func (p *planner) checkRotation(name string, users []string) {
	var outside []string
	for _, svc := range users {
		if !p.inSelection(svc) {
			outside = append(outside, svc)
		}
	}
	if len(outside) > 0 {
		p.problems = append(p.problems, &RotationError{Secret: name, Outside: outside})
	}
}

// authority keeps the environment's CA when it is still good, else mints
// one. It does nothing when no TLS source exists.
func (p *planner) authority() error {
	hasTLS := slices.ContainsFunc(slices.Collect(maps.Values(p.spec.Stack.Secrets)),
		func(s stack.SecretSource) bool { return s.TLS != nil })
	if !hasTLS {
		return nil
	}
	name := p.spec.Identity.CASecretName()
	old, err := p.existing(name)
	if err != nil {
		return err
	}
	now := p.deps.Clock.Now()
	if old != nil {
		if ca, ok := parseAuthority(old, now); ok {
			p.ca = ca
			p.add(name, KindAuthority, corev1.SecretTypeTLS, old.Data, old)
			return nil
		}
		// Every TLS consumer trusts the CA, so rotating it reaches them all.
		var users []string
		for n, src := range p.spec.Stack.Secrets {
			if src.TLS != nil {
				users = append(users, p.consumers[n]...)
			}
		}
		slices.Sort(users)
		p.checkRotation(name, slices.Compact(users))
	}
	ca, err := newAuthority(p.deps.Rand, p.spec.Identity.Name+" "+p.spec.Namespace, now)
	if err != nil {
		return err
	}
	p.ca = ca
	p.add(name, KindAuthority, corev1.SecretTypeTLS, ca.data(), old)
	return nil
}

// externals checks every Secret a selected service refers to that the
// stack does not make: it must exist, with the key asked for.
func (p *planner) externals() error {
	refs := p.externalRefs()
	for _, name := range slices.Sorted(maps.Keys(refs)) {
		s, err := p.deps.Reader.Secret(p.ctx, p.spec.Namespace, name)
		if err != nil {
			return fmt.Errorf("secret: reading %s/%s: %w", p.spec.Namespace, name, err)
		}
		if s == nil {
			p.problems = append(p.problems, &MissingError{Namespace: p.spec.Namespace, Name: name})
			continue
		}
		keys := slices.Sorted(slices.Values(refs[name]))
		for _, k := range keys {
			if _, ok := s.Data[k]; k != "" && !ok {
				p.problems = append(p.problems, &MissingError{Namespace: p.spec.Namespace, Name: name, Key: k})
			}
		}
		p.out.entries = append(p.out.entries, entry{
			name: name, kind: KindExternal, action: Keep, secretType: s.Type, external: true,
			keys:        slices.Sorted(maps.Keys(s.Data)),
			fingerprint: fingerprint(p.spec.Namespace, name, s.Data), consumers: p.consumers[name],
		})
	}
	return nil
}

// externalRefs maps each Secret a selected service uses that the stack does
// not make to the keys asked of it.
func (p *planner) externalRefs() map[string][]string {
	refs := map[string][]string{}
	for _, name := range slices.Sorted(maps.Keys(p.spec.Services)) {
		if !p.inSelection(name) {
			continue
		}
		for _, ref := range p.spec.Services[name].Model.Secrets {
			if _, made := p.spec.Stack.Secrets[ref.Ref]; !made && !slices.Contains(refs[ref.Ref], ref.Key) {
				refs[ref.Ref] = append(refs[ref.Ref], ref.Key)
			}
		}
	}
	return refs
}

// fingerprint hashes a Secret's data, salted by where it lives. It changes
// exactly when the data does.
func fingerprint(namespace, name string, data map[string][]byte) string {
	parts := make([][]byte, 0, 2+2*len(data))
	parts = append(parts, []byte(namespace), []byte(name))
	for _, k := range slices.Sorted(maps.Keys(data)) {
		parts = append(parts, []byte(k), data[k])
	}
	return identity.Hash(parts...)
}
