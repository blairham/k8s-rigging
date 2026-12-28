// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"

	clusters "github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/existing"
	"github.com/blairham/stack-spec/backends"
	"github.com/blairham/stack-spec/engine"
	spec "github.com/blairham/stack-spec/stack"
	"github.com/hashicorp/cli"
	flags "github.com/jessevdk/go-flags"

	rigging "github.com/blairham/k8s-rigging"
	"github.com/blairham/k8s-rigging/cluster"
)

// Meta is embedded in every command: the UI, the raw streams, the context
// and the options every command takes.
type Meta struct {
	UI cli.Ui
	// Out and Err are the raw streams, for tables and JSON.
	Out, Err io.Writer
	ctx      context.Context
	backend  *backends.Flags
	version  string
	general  GeneralOptions
}

// GeneralOptions are accepted by every command.
type GeneralOptions struct {
	Dir   string   `long:"dir"   short:"C" value-name:"PATH"`
	Env   string   `long:"env"   short:"e" value-name:"NAME"`
	Owner string   `long:"owner"           value-name:"NAME"`
	Files []string `long:"file"  short:"f" value-name:"FILE"`
}

// generalHelp is the help block for the general options.
func generalHelp() string {
	return `General Options:

  -C, -dir=<path>
    The project directory, where stack.yaml and backends.yaml are.
    Defaults to the current directory.

  -f, -file=<file>
    A stack file, relative to the project directory. Repeat it to merge
    several files in order. Defaults to stack.yaml, then
    stack.local.yaml when it exists.

  -e, -env=<name>
    The environment's name. Defaults to the stack's name.

  -owner=<name>
    Who the environment belongs to, so two people can run environments
    of the same name on one cluster. Defaults to none.`
}

// backendHelp is the help block for the backend options.
func backendHelp() string {
	return `Backend Options:

  The cluster and engine come from backends.yaml in the project
  directory, then backends.yaml in the user's config directory
  (k8s-rigging/backends.yaml), then these flags, which win.

  -backend=<name>
    The backend to use, from backends.yaml. Defaults to the file's
    default:.

  -cluster=<provider>
    The cluster provider. This build has one: existing.

  -engine=<name>
    The engine. This build has one: k8s-rigging.

  -vcluster, -no-vcluster
    Layer a vcluster on the cluster, or not. This build has no vcluster
    support, so -vcluster is refused.

  -addon=<name>, -no-addon=<name>
    Install an add-on, or do not install one the files name; each is
    repeatable. This build has no add-ons, so naming one is refused.

  -kubeconfig=<path>
    The existing provider's kubeconfig file. Defaults to the first file
    in $KUBECONFIG, else ~/.kube/config.

  -context=<name>
    The existing provider's kubeconfig context. Defaults to the file's
    current context. The current context is never changed.`
}

// helpText fills in the option blocks a command's help asks for.
func helpText(s string) string {
	s = strings.ReplaceAll(s, "{{general}}", generalHelp())
	s = strings.ReplaceAll(s, "{{backend}}", backendHelp())
	return strings.TrimSpace(s)
}

// registry is every cluster provider and engine this build ships.
func registry() *backends.Registry {
	reg := backends.NewRegistry()
	if err := providers().AddTo(reg); err != nil {
		panic(err) // fixed, distinct names
	}
	if err := reg.AddEngine(rigging.Entry()); err != nil {
		panic(err)
	}
	return reg
}

// providers is every cluster provider this build ships.
func providers() *clusters.Registry {
	reg := clusters.NewRegistry()
	if err := reg.Register(existing.Driver()); err != nil {
		panic(err) // one fixed name
	}
	return reg
}

// owner marks what this build's providers create.
const owner = "k8s-rigging"

// Parse reads the general and backend options and the command's own into
// opts (nil when it has none). It returns the positional arguments, and
// false when parsing failed and the error has been printed.
func (m *Meta) Parse(name string, opts any, args []string) ([]string, bool) {
	p := flags.NewNamedParser(Name+" "+name, flags.PassDoubleDash)
	if _, err := p.AddGroup("General Options", "", &m.general); err != nil {
		m.UI.Error(err.Error())
		return nil, false
	}
	if opts != nil {
		if _, err := p.AddGroup("Options", "", opts); err != nil {
			m.UI.Error(err.Error())
			return nil, false
		}
	}
	bf, err := backends.AddFlags(p, registry())
	if err != nil {
		m.UI.Error(err.Error())
		return nil, false
	}
	m.backend = bf
	rest, err := p.ParseArgs(dashes(args))
	if err != nil {
		m.UI.Error(fmt.Sprintf("Error parsing options: %v", err))
		m.UI.Error(fmt.Sprintf("Run '%s %s -help' for the options.", Name, name))
		return nil, false
	}
	return rest, true
}

// dashes accepts Nomad's single-dash long options (-env=x) as well as
// --env=x. A single letter (-e) stays a short option.
func dashes(args []string) []string {
	out := make([]string, 0, len(args))
	for i, a := range args {
		if a == "--" {
			return append(out, args[i:]...)
		}
		if len(a) > 2 && a[0] == '-' && a[1] != '-' && a[2] != '=' {
			a = "-" + a
		}
		out = append(out, a)
	}
	return out
}

// usage reports a wrong command line.
func (m *Meta) usage(name, msg string) int {
	m.UI.Error(msg)
	m.UI.Error(fmt.Sprintf("Run '%s %s -help' for the usage.", Name, name))
	return ExitUsage
}

// fail reports an error and returns the exit code.
func (m *Meta) fail(err error) int {
	if err == nil {
		return ExitOK
	}
	if errors.Is(err, context.Canceled) {
		m.UI.Error("Error: interrupted")
		return ExitError
	}
	m.UI.Error("Error: " + err.Error())
	return ExitError
}

// dir is the project directory.
func (m *Meta) dir() (string, error) {
	if m.general.Dir != "" {
		return m.general.Dir, nil
	}
	return os.Getwd()
}

// loadStack reads the stack and checks it with the engine, which reports
// the model's problems and every kubernetes block's in one error.
func (m *Meta) loadStack() (*spec.Stack, error) {
	s, err := m.readStack()
	if err != nil {
		return nil, err
	}
	eng, err := m.engine(&backends.Resolved{Engine: backends.Value[string]{Value: rigging.EngineName}})
	if err != nil {
		return nil, err
	}
	return s, eng.Check(m.ctx, s, nil)
}

// readStack reads the stack's files, checking nothing.
func (m *Meta) readStack() (*spec.Stack, error) {
	dir, err := m.dir()
	if err != nil {
		return nil, err
	}
	return spec.Load(m.ctx, spec.LoadOptions{Root: os.DirFS(dir), Files: m.general.Files})
}

// ref names the environment: -env, else the stack's name. s may be nil, in
// which case the stack is loaded only when -env is not given.
func (m *Meta) ref(s *spec.Stack) (engine.Ref, error) {
	name := m.general.Env
	if name == "" {
		if s == nil {
			var err error
			if s, err = m.readStack(); err == nil {
				err = spec.Validate(s)
			}
			if err != nil {
				return engine.Ref{}, fmt.Errorf("naming the environment from the stack (or pass -env): %w", err)
			}
		}
		name = s.Name
	}
	return engine.Ref{Name: name, Owner: m.general.Owner}, nil
}

// userBackends is the user's backends file: k8s-rigging/backends.yaml in
// the user's config directory.
func userBackends() (dir, name string, err error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", "", err
	}
	return filepath.Join(base, Name), backends.FileName(), nil
}

// resolve chooses the cluster and engine from the backends files and the
// flags.
func (m *Meta) resolve() (*backends.Resolved, error) {
	dir, err := m.dir()
	if err != nil {
		return nil, err
	}
	project, err := backends.Load(m.ctx, os.DirFS(dir), backends.FileName())
	if err != nil {
		return nil, err
	}
	var user *backends.File
	if udir, uname, uerr := userBackends(); uerr == nil {
		if user, err = backends.Load(m.ctx, os.DirFS(udir), uname); err != nil {
			return nil, err
		}
	}
	res, err := backends.Resolve(backends.Input{Flags: m.backend, Project: project, User: user}, registry())
	if err != nil {
		return nil, explainDefault(err)
	}
	if res.VCluster.Value {
		return nil, fmt.Errorf("vcluster (set by %s) is not supported by this build", res.VCluster.Layer)
	}
	return res, nil
}

// explainDefault adds a hint when the only problem is the built-in default
// provider, which this build does not ship.
func explainDefault(err error) error {
	var u *backends.UnknownError
	if errors.As(err, &u) && u.Kind == backends.KindProvider && u.Layer == backends.LayerBuiltIn {
		return fmt.Errorf("%w\nName a cluster with -cluster existing, or in backends.yaml", err)
	}
	return err
}

// target is a resolved backend, opened.
type target struct {
	resolved *backends.Resolved
	session  *cluster.Session
	engine   *rigging.Engine
}

// open resolves the backend and connects to its cluster.
func (m *Meta) open() (*target, error) {
	res, err := m.resolve()
	if err != nil {
		return nil, err
	}
	sess, err := m.session(res)
	if err != nil {
		return nil, err
	}
	eng, err := m.engine(res)
	if err != nil {
		return nil, err
	}
	return &target{resolved: res, session: sess, engine: eng}, nil
}

func (m *Meta) session(res *backends.Resolved) (*cluster.Session, error) {
	name, options := res.Provider.Value, res.ProviderOptions.Value
	if name == existing.Name() {
		opts, _ := options.(*existing.Options) //nolint:errcheck // nil is handled below
		if opts == nil {
			opts = &existing.Options{}
		}
		if opts.Kubeconfig == "" {
			opts.Kubeconfig = defaultKubeconfig()
		}
		// The provider takes only an absolute path: the library never reads
		// the working directory, so the command resolves it.
		abs, err := filepath.Abs(opts.Kubeconfig)
		if err != nil {
			return nil, err
		}
		opts.Kubeconfig = abs
		options = opts
	}
	p, err := providers().Open(m.ctx, name, options, clusters.Settings{Owner: owner})
	if err != nil {
		return nil, err
	}
	s, err := p.Open(m.ctx, clusters.Ref{})
	if err != nil {
		return nil, err
	}
	return cluster.FromProvider(s), nil
}

// defaultKubeconfig is kubectl's choice: the first file in $KUBECONFIG,
// else ~/.kube/config.
func defaultKubeconfig() string {
	for _, p := range filepath.SplitList(os.Getenv("KUBECONFIG")) {
		if p != "" {
			return p
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".kube", "config")
}

func (m *Meta) engine(res *backends.Resolved) (*rigging.Engine, error) {
	reg := engine.NewRegistry()
	if err := reg.Register(rigging.Driver(rigging.Options{Env: os.LookupEnv})); err != nil {
		return nil, err
	}
	e, err := reg.Open(res.Engine.Value, res.EngineOptions.Value)
	if err != nil {
		return nil, err
	}
	r, ok := e.(*rigging.Engine)
	if !ok {
		return nil, fmt.Errorf("engine %q is not supported by this build", res.Engine.Value)
	}
	return r, nil
}

// writeJSON prints v as indented JSON.
func (m *Meta) writeJSON(v any) int {
	enc := json.NewEncoder(m.Out)
	enc.SetIndent("", "  ")
	return m.fail(enc.Encode(v))
}

// backendLines describes the chosen backend and which layer set each part.
func backendLines(res *backends.Resolved) []string {
	from := func(l backends.Layer, b string) string {
		if l == backends.LayerBackend {
			return fmt.Sprintf("backend %s", b)
		}
		return string(l)
	}
	lines := []string{
		fmt.Sprintf("cluster provider  %s  (%s)", res.Provider.Value, from(res.Provider.Layer, res.Provider.Backend)),
		fmt.Sprintf("engine            %s  (%s)", res.Engine.Value, from(res.Engine.Layer, res.Engine.Backend)),
	}
	if res.Backend.Value != "" {
		lines = append(lines, fmt.Sprintf("backend           %s  (%s)", res.Backend.Value, res.Backend.Layer))
	}
	return lines
}

// events prints an engine's progress to standard error.
func (m *Meta) events() engine.EventSink {
	return engine.EventFunc(func(ev engine.Event) {
		line := "[" + string(ev.Phase) + "]"
		if ev.Service != "" {
			line += " " + ev.Service + ":"
		}
		m.UI.Error(line + " " + ev.Message)
	})
}

// table prints rows of tab-separated columns, aligned, under header.
func (m *Meta) table(header string, rows []string) int {
	tw := tabwriter.NewWriter(m.Out, 0, 4, 2, ' ', 0)
	for _, line := range append([]string{header}, rows...) {
		if _, err := fmt.Fprintln(tw, line); err != nil {
			return m.fail(err)
		}
	}
	return m.fail(tw.Flush())
}

// release closes the target's session. A failure to close changes nothing
// the command did, so it is a warning.
func (m *Meta) release(t *target) {
	if err := t.session.Close(); err != nil {
		m.UI.Warn("Warning: closing the cluster session: " + err.Error())
	}
}
