// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"fmt"
	"slices"
	"strings"
	"time"

	spec "github.com/blairham/stack-spec/stack"
)

// The fields that moved from the kubernetes block into stack-spec's model.
const (
	keyFiles    = "files"
	keyInit     = "init"
	keySidecars = "sidecars"
	keyFSGroup  = "fsGroup"
)

// adoptModel takes a service's files, init steps, sidecars and fsGroup from
// the model into f, so they are checked and turned into settings exactly as
// the kubernetes block's were, with problems at the model's paths. The
// block's own forms still work for one release, with a warning naming where
// each moves; a field set in both places is an error.
func (l *loader) adoptModel(b spec.Block, prefix string, svc spec.Service, f *fileService) {
	f.paths = map[string]string{}
	both := func(key string, inModel, inBlock bool) bool {
		bp := prefix + ".kubernetes." + key
		switch {
		case inModel && inBlock:
			l.problems = append(l.problems, spec.Problem{
				Path: bp, Location: b.Location(),
				Message: fmt.Sprintf("is set both here and as %s.%s: keep only %s.%s", prefix, key, prefix, key),
			})
			return false
		case inBlock:
			l.out.Warnings = append(l.out.Warnings, spec.Problem{
				Path: bp, Location: b.Location(),
				Message: fmt.Sprintf("is deprecated and will be removed in the next release: move it to %s.%s", prefix, key),
			})
			return false
		}
		// A field the model's validation already refused is not checked
		// again, so one mistake is reported once.
		return inModel && !l.modelRefused(prefix+"."+key)
	}
	if both(keyFiles, len(svc.Files) > 0, len(f.Files) > 0) {
		f.Files, f.paths[keyFiles] = l.modelFiles(prefix+".files", svc.Files), prefix+".files"
	}
	if both(keyInit, len(svc.Init) > 0, len(f.Init) > 0) {
		f.Init, f.paths[keyInit] = l.modelContainers(prefix+".init", svc.Init), prefix+".init"
	}
	if both(keySidecars, len(svc.Sidecars) > 0, len(f.Sidecars) > 0) {
		f.Sidecars, f.paths[keySidecars] = l.modelContainers(prefix+".sidecars", svc.Sidecars), prefix+".sidecars"
	}
	if both(keyFSGroup, svc.FSGroup != nil, f.FSGroup.Set) {
		f.FSGroup, f.paths[keyFSGroup] = at[int64]{V: int64(*svc.FSGroup), Set: true}, prefix+".fsGroup"
	}
}

// path is where a field of the service's settings was written: under the
// model when it came from there, else in the kubernetes block at p.
func (f fileService) path(p, key string) string {
	if mp, ok := f.paths[key]; ok {
		return mp
	}
	return p + "." + key
}

func set[T any](v T) at[T] { return at[T]{V: v, Set: true} }

// modelRefused reports whether a problem is already recorded at p or under it.
func (l *loader) modelRefused(p string) bool {
	return slices.ContainsFunc(l.problems, func(pr spec.Problem) bool {
		return pr.Path == p || strings.HasPrefix(pr.Path, p+".") || strings.HasPrefix(pr.Path, p+"[")
	})
}

// sharedStorage marks the sidecars the block's sharedStorage names. It is
// for the model's sidecars, which have no field of their own for it.
func (l *loader) sharedStorage(b spec.Block, p string, f fileService, sidecars []Container) {
	for i, name := range f.SharedStorage {
		j := slices.IndexFunc(sidecars, func(c Container) bool { return c.Name == name.V })
		if j < 0 {
			errorf(l, b, name, fmt.Sprintf("%s.sharedStorage[%d]", p, i), "the service has no sidecar named %q", name.V)
			continue
		}
		sidecars[j].SharedStorage = true
	}
}

func (l *loader) modelFiles(p string, in []spec.File) []fileFile {
	out := make([]fileFile, 0, len(in))
	for i, f := range in {
		if f.Source != "" {
			l.problems = append(l.problems, spec.Problem{
				Path:    fmt.Sprintf("%s[%d].source", p, i),
				Message: "was not read: load the stack with stack-spec's Load, which reads a source into content",
			})
		}
		ff := fileFile{Path: set(f.Path), Content: set(f.Content)}
		if f.Mode != nil {
			ff.Mode = set(*f.Mode)
		}
		out = append(out, ff)
	}
	return out
}

func (l *loader) modelContainers(p string, in []spec.Container) []fileContainer {
	out := make([]fileContainer, 0, len(in))
	for i, c := range in {
		cp := fmt.Sprintf("%s[%d]", p, i)
		fc := fileContainer{
			Name:       set(c.Name),
			Entrypoint: c.Entrypoint.Argv(),
			Command:    c.Command.Argv(),
			Files:      l.modelFiles(cp+".files", c.Files),
			Readiness:  modelReadiness(c.Readiness),
		}
		if c.Image != "" {
			fc.Image = set(c.Image)
		}
		if c.OwnEnvironment {
			fc.Inherit = set(false)
		}
		for k, v := range c.Environment {
			if fc.Environment == nil {
				fc.Environment = map[string]at[string]{}
			}
			fc.Environment[k] = set(v)
		}
		for j, port := range c.Ports {
			if port.Protocol == spec.UDP {
				l.problems = append(l.problems, spec.Problem{
					Path:    fmt.Sprintf("%s.ports[%d].protocol", cp, j),
					Message: "a sidecar's port is published by the service's Service over TCP: udp is not supported",
				})
			}
			fc.Ports = append(fc.Ports, filePort{Name: set(port.Name), Container: set(port.Container)})
		}
		if r := c.Resources; r != nil {
			fc.Resources = &fileResources{
				CPURequest: set(r.CPURequest), CPULimit: set(r.CPULimit),
				MemoryRequest: set(r.MemoryRequest), MemoryLimit: set(r.MemoryLimit),
			}
		}
		out = append(out, fc)
	}
	return out
}

func modelReadiness(r *spec.Readiness) *fileReadiness {
	if r == nil {
		return nil
	}
	out := &fileReadiness{Exec: r.Exec, Retries: set(r.Retries)}
	if r.HTTP != nil {
		out.HTTP = &fileHTTPProbe{Port: set(r.HTTP.Port), Path: set(r.HTTP.Path)}
	}
	if r.TCP != nil {
		out.TCP = &fileTCPProbe{Port: set(r.TCP.Port)}
	}
	dur := func(d time.Duration) at[string] {
		if d == 0 {
			return at[string]{}
		}
		return set(d.String())
	}
	out.Interval, out.Timeout, out.StartPeriod = dur(r.Interval), dur(r.Timeout), dur(r.StartPeriod)
	return out
}
