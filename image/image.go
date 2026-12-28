// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package image builds a stack's images and delivers them to a registry the
// cluster pulls from. It is registry-neutral: any OCI registry, with
// standard docker credentials from an injected keychain, and no code for
// any one provider.
//
// A build runs docker buildx with the docker exporter to a file in a
// scratch directory, and the image is pushed from this process, so a push
// to a registry on localhost (a cluster's local registry, or a port-forward
// to one in the cluster) works even when docker's daemon runs in a VM.
//
// Every image is tagged by its content ([ContentTag]): an image whose tag
// the registry already has is not built again.
package image

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/blairham/stack-spec/engine"
	spec "github.com/blairham/stack-spec/stack"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"github.com/google/go-containerregistry/pkg/v1/tarball"

	"github.com/blairham/k8s-rigging/capability"
)

// Cmd is one program run.
type Cmd struct {
	Name string
	Dir  string
	Args []string
	Env  []string
}

// Runner runs a program and returns its combined output.
type Runner interface {
	Run(ctx context.Context, c Cmd) ([]byte, error)
}

// Exec runs programs with os/exec.
type Exec struct{}

// Run runs c.
func (Exec) Run(ctx context.Context, c Cmd) ([]byte, error) {
	cmd := exec.CommandContext(ctx, c.Name, c.Args...) //nolint:gosec // the caller's docker, with arguments built here
	cmd.Env, cmd.Dir = c.Env, c.Dir
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	return out.Bytes(), err
}

// Builder builds images with docker buildx and pushes them.
type Builder struct {
	// Keychain gives registry credentials; nil means anonymous. A tool
	// passes authn.DefaultKeychain for docker's own credentials.
	Keychain authn.Keychain
	// Runner runs docker; nil means [Exec].
	Runner Runner
	// Transport carries registry requests; nil means the default.
	Transport http.RoundTripper
	// Docker is the docker program; empty means "docker".
	Docker string
	// Platform is the platform to build for, such as "linux/amd64";
	// empty means docker's default.
	Platform string
	// Scratch is a directory for each build's image file before it is
	// pushed. Required: the library never picks a temporary directory.
	Scratch string
	// Env is docker's environment; nil inherits this process's.
	Env []string
}

// ErrNoScratch means a Builder was used with no Scratch directory.
const ErrNoScratch Error = "image: the builder has no scratch directory"

// Error is a constant error.
type Error string

// Error returns the message.
func (e Error) Error() string { return string(e) }

// BuildError is a failed docker build, with what docker printed.
type BuildError struct {
	Err     error
	Service string
	Output  string
}

// Error names the service and the failure, with docker's last lines.
func (e *BuildError) Error() string {
	out := strings.TrimSpace(e.Output)
	if lines := strings.Split(out, "\n"); len(lines) > 20 {
		out = strings.Join(lines[len(lines)-20:], "\n")
	}
	return fmt.Sprintf("building the image of service %s: %v\n%s", e.Service, e.Err, out)
}

// Unwrap returns the underlying error.
func (e *BuildError) Unwrap() error { return e.Err }

// Repository is where a service's image is pushed under reg's host: the
// stack's name, then the service's.
func Repository(stackName, service string) string {
	return strings.ToLower(cmpOr(stackName, "stack") + "/" + service)
}

// Ensure makes sure every service of s that is built has its image in reg,
// building and pushing the ones the registry lacks, and returns the
// reference the cluster pulls for each, by service name. root is the
// directory the stack's build contexts are relative to. Events, if not
// nil, hears each image built or found.
func (b *Builder) Ensure(
	ctx context.Context,
	root string,
	s *spec.Stack,
	reg capability.Registry,
	events func(engine.Event),
) (map[string]string, error) {
	emit := func(svc, msg string) {
		if events != nil {
			events(engine.Event{Phase: engine.PhaseBuild, Service: svc, Message: msg})
		}
	}
	if reg.Push == "" {
		return nil, Error("image: the registry has no push host")
	}
	tags, err := Tags(root, s, b.Platform)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, svc := range slices.Sorted(maps.Keys(tags)) {
		bld := s.Services[svc].Build
		repo, tag := Repository(s.Name, svc), tags[svc]
		push := reg.Push + "/" + repo + ":" + tag
		ref, err := name.ParseReference(push)
		if err != nil {
			return nil, fmt.Errorf("service %s: %w", svc, err)
		}
		has, err := b.has(ctx, ref)
		if err != nil {
			return nil, fmt.Errorf("service %s: looking for %s: %w", svc, push, err)
		}
		if has {
			emit(svc, "image "+push+" is already pushed")
		} else {
			emit(svc, "building "+push)
			if err := b.build(ctx, root, svc, *bld, ref); err != nil {
				return nil, err
			}
			emit(svc, "pushed "+push)
		}
		out[svc] = reg.PullHost() + "/" + repo + ":" + tag
	}
	return out, nil
}

// Tags gives the content tag of every service of s that is built, by
// service name, without building anything.
func Tags(root string, s *spec.Stack, platform string) (map[string]string, error) {
	out := map[string]string{}
	for svc, sv := range s.Services {
		if sv.Build == nil {
			continue
		}
		tag, err := ContentTag(os.DirFS(root), *sv.Build, platform)
		if err != nil {
			return nil, fmt.Errorf("service %s: %w", svc, err)
		}
		out[svc] = tag
	}
	return out, nil
}

// Refs gives the reference the cluster would pull for every service of s
// that is built, by service name, without building or pushing anything.
func Refs(root string, s *spec.Stack, reg capability.Registry, platform string) (map[string]string, error) {
	tags, err := Tags(root, s, platform)
	if err != nil {
		return nil, err
	}
	for svc, tag := range tags {
		tags[svc] = reg.PullHost() + "/" + Repository(s.Name, svc) + ":" + tag
	}
	return tags, nil
}

func (b *Builder) options(ctx context.Context) []remote.Option {
	kc := b.Keychain
	if kc == nil {
		kc = authn.NewMultiKeychain()
	}
	opts := []remote.Option{remote.WithContext(ctx), remote.WithAuthFromKeychain(kc)}
	if b.Transport != nil {
		opts = append(opts, remote.WithTransport(b.Transport))
	}
	return opts
}

// has reports whether the registry has ref.
func (b *Builder) has(ctx context.Context, ref name.Reference) (bool, error) {
	_, err := remote.Head(ref, b.options(ctx)...)
	if err == nil {
		return true, nil
	}
	var te *transport.Error
	if errors.As(err, &te) && te.StatusCode == http.StatusNotFound {
		return false, nil
	}
	return false, err
}

// build runs docker buildx to a file in Scratch, then pushes the image.
func (b *Builder) build(ctx context.Context, root, svc string, bld spec.Build, ref name.Reference) (err error) {
	if b.Scratch == "" {
		return ErrNoScratch
	}
	dir, err := os.MkdirTemp(b.Scratch, "build-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	file := filepath.Join(dir, "image.tar")
	contextDir := filepath.Join(root, filepath.FromSlash(cmpOr(bld.Context, ".")))
	args := []string{
		"buildx", "build",
		"--file", filepath.Join(contextDir, filepath.FromSlash(cmpOr(bld.Dockerfile, "Dockerfile"))),
		"--tag", ref.String(),
		"--output", "type=docker,dest=" + file,
	}
	if bld.Target != "" {
		args = append(args, "--target", bld.Target)
	}
	if b.Platform != "" {
		args = append(args, "--platform", b.Platform)
	}
	for _, k := range slices.Sorted(maps.Keys(bld.Args)) {
		args = append(args, "--build-arg", k+"="+bld.Args[k])
	}
	args = append(args, contextDir)
	run := b.Runner
	if run == nil {
		run = Exec{}
	}
	if out, runErr := run.Run(
		ctx,
		Cmd{Name: cmpOr(b.Docker, "docker"), Args: args, Env: b.Env, Dir: root},
	); runErr != nil {
		return &BuildError{Service: svc, Err: runErr, Output: string(out)}
	}
	tag, err := name.NewTag(ref.String())
	if err != nil {
		return err
	}
	img, err := tarball.ImageFromPath(file, &tag)
	if err != nil {
		return fmt.Errorf("reading the image of service %s: %w", svc, err)
	}
	if err = remote.Write(ref, img, b.options(ctx)...); err != nil {
		return fmt.Errorf("pushing the image of service %s to %s: %w", svc, ref, err)
	}
	return nil
}
