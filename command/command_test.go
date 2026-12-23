// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/blairham/stack-spec/backends"

	"github.com/blairham/k8s-rigging/cluster/existing"
)

var update = flag.Bool("update", false, "rewrite docs/cli.md")

// run runs the command line against the project directory dir.
func run(t *testing.T, dir string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errb bytes.Buffer
	code = RunCustom(t.Context(), "test", append(args, "-dir="+dir), strings.NewReader(""), &out, &errb)
	return code, out.String(), errb.String()
}

// project makes a project directory holding files, and points HOME, the
// config directory and KUBECONFIG into the test's own temporary
// directories, away from the real ones.
func project(t *testing.T, files map[string]string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("KUBECONFIG", filepath.Join(home, "no-kubeconfig"))
	dir := t.TempDir()
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// optionsOf are each command's own options, for the help check.
func optionsOf() map[string]any {
	opts := map[string]any{}
	for name, f := range Commands(&Meta{}) {
		c, err := f()
		if err != nil {
			continue
		}
		if o := reflect.ValueOf(c).Elem().FieldByName("opts"); o.IsValid() {
			opts[name] = reflect.New(o.Type()).Elem().Interface()
		}
	}
	return opts
}

// missingOptions returns every long and short option of typ that help does
// not show as a whole token: "-jsonl" does not count for an option -json.
func missingOptions(help string, typ reflect.Type) []string {
	var missing []string
	for f := range typ.Fields() {
		if long := f.Tag.Get("long"); long != "" {
			if !regexp.MustCompile(`(^|[\s,])-` + regexp.QuoteMeta(long) + `([=,\s]|$)`).MatchString(help) {
				missing = append(missing, "-"+long)
			}
		}
		if short := f.Tag.Get("short"); short != "" {
			if !regexp.MustCompile(`(^|\s)-` + regexp.QuoteMeta(short) + `,`).MatchString(help) {
				missing = append(missing, "-"+short)
			}
		}
	}
	return missing
}

func TestHelpListsEveryOption(t *testing.T) {
	shared := []reflect.Type{
		reflect.TypeFor[GeneralOptions](), reflect.TypeFor[backends.Flags](), reflect.TypeFor[existing.Options](),
	}
	opts := optionsOf()
	for name, f := range Commands(&Meta{}) {
		c, err := f()
		if err != nil {
			t.Fatal(err)
		}
		types := shared
		if name == cmdVersion {
			types = nil
		}
		if o, ok := opts[name]; ok {
			types = append(slices.Clone(types), reflect.TypeOf(o))
		}
		for _, typ := range types {
			if m := missingOptions(c.Help(), typ); len(m) > 0 {
				t.Errorf("%s: %v not in its help", name, m)
			}
		}
	}
	if len(opts) == 0 {
		t.Error("no command's own options were found: the check above checked none of them")
	}
}

// TestHelpCheckCanFail shows the check firing, and matching whole tokens.
func TestHelpCheckCanFail(t *testing.T) {
	type opts struct {
		Env   string `long:"env"   short:"e"`
		Owner string `long:"owner"`
		JSON  bool   `long:"json"`
	}
	help := "  -jsonl\n    Not the same option.\n\n  -env=<name>\n  -owner=<name>\n"
	if got := missingOptions(
		help,
		reflect.TypeFor[opts](),
	); !slices.Equal(
		slices.Sorted(slices.Values(got)),
		[]string{"-e", "-json"},
	) {
		t.Errorf("missing = %v, want [-e -json]", got)
	}
}

func TestEveryCommandDescribesItself(t *testing.T) {
	ref := Reference()
	for name, f := range Commands(&Meta{}) {
		c, err := f()
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(c.Help(), "Usage: k8s-rigging "+name) {
			t.Errorf("%s: help does not start with its usage line", name)
		}
		if s := c.Synopsis(); s == "" || strings.HasSuffix(s, ".") {
			t.Errorf("%s: synopsis %q", name, s)
		}
		if !strings.Contains(ref, "\n## "+name+"\n") {
			t.Errorf("%s is not in the reference", name)
		}
	}
}

// stale describes the first line where the documented reference differs
// from the generated one, or returns "" when they agree.
func stale(doc, gen string) string {
	d, g := strings.Split(doc, "\n"), strings.Split(gen, "\n")
	for i := range max(len(d), len(g)) {
		var dl, gl string
		if i < len(d) {
			dl = d[i]
		}
		if i < len(g) {
			gl = g[i]
		}
		if dl != gl {
			return fmt.Sprintf("line %d: %q, want %q", i+1, dl, gl)
		}
	}
	return ""
}

func TestCLIReferenceIsCurrent(t *testing.T) {
	path := filepath.Join("..", "docs", "cli.md")
	gen := Reference()
	if *update {
		if err := os.WriteFile(path, []byte(gen), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	doc, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if d := stale(string(doc), gen); d != "" {
		t.Errorf("docs/cli.md is stale at %s: run make docs", d)
	}
}

// TestReferenceCheckCanFail shows the staleness check firing on a one-word
// change in one command's help, and on an added line.
func TestReferenceCheckCanFail(t *testing.T) {
	gen := Reference()
	edited := strings.Replace(gen, "Remove the environment", "Remove the environments", 1)
	if edited == gen {
		t.Fatal("the edit changed nothing: the check below would test nothing")
	}
	if stale(edited, gen) == "" || stale(gen+"more\n", gen) == "" {
		t.Error("a changed reference was not reported")
	}
}

func TestDashes(t *testing.T) {
	got := dashes([]string{"-env=web", "-e", "web", "--owner", "a", "-C=dir", "--", "-json"})
	want := []string{"--env=web", "-e", "web", "--owner", "a", "-C=dir", "--", "-json"}
	if !slices.Equal(got, want) {
		t.Errorf("dashes = %q", got)
	}
}

const goodStack = `name: shop
services:
  web:
    image: example.dev/web:1
    ports: [{container: 3000}]
`

// readmeBackends is the backends.yaml README.md shows.
const readmeBackends = `backends:
  dev:
    cluster:
      provider: existing
      options: {context: dev}   # a context of your kubeconfig; the current one by default
default: dev
`

func TestValidate(t *testing.T) {
	for _, tt := range []struct {
		files map[string]string
		name  string
		want  string
		args  []string
		code  int
	}{
		{name: "valid", files: map[string]string{"stack.yaml": goodStack}, code: ExitOK, want: `"shop" is valid`},
		{name: "bad block", files: map[string]string{
			"stack.yaml": goodStack + "kubernetes:\n  isolation: sometimes\n",
		}, code: ExitError, want: "stack.yaml:7"},
		{name: "no stack", code: ExitError, want: "stack.yaml"},
		{name: "unknown option", files: map[string]string{"stack.yaml": goodStack}, args: []string{"-nope"}, code: ExitUsage, want: "nope"},
		{name: "an argument", files: map[string]string{"stack.yaml": goodStack}, args: []string{"web"}, code: ExitUsage, want: "no arguments"},
		{name: "bad backends", files: map[string]string{
			"stack.yaml": goodStack, "backends.yaml": "backends:\n  here: {cluster: {provider: elsewhere}}\ndefault: here\n",
		}, code: ExitError, want: "existing"},
		{name: "the README's backends", files: map[string]string{
			"stack.yaml": goodStack, "backends.yaml": readmeBackends,
		}, code: ExitOK, want: "valid"},
		{name: "vcluster", files: map[string]string{"stack.yaml": goodStack}, args: []string{"-cluster=existing", "-vcluster"}, code: ExitError, want: "vcluster"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := project(t, tt.files)
			code, out, errOut := run(t, dir, append([]string{"validate"}, tt.args...)...)
			if code != tt.code || !strings.Contains(out+errOut, tt.want) {
				t.Errorf("exit %d, want %d; output:\n%s%s", code, tt.code, out, errOut)
			}
		})
	}
}

// TestEveryProblemAtOnce: a model problem does not hide a kubernetes
// block's. validate, plan and up all report both, before any cluster is
// chosen or contacted.
func TestEveryProblemAtOnce(t *testing.T) {
	dir := project(t, map[string]string{
		"stack.yaml":       goodStack + "    dependsOn: {db: {condition: started}}\n",
		"stack.local.yaml": "kubernetes:\n  isolation: sometimes\n",
	})
	for _, cmd := range []string{"validate", "plan", "up"} {
		code, out, errOut := run(t, dir, cmd)
		got := out + errOut
		if code != ExitError || !strings.Contains(got, "dependsOn") || !strings.Contains(got, "isolation") {
			t.Errorf("%s: exit %d, want both problems:\n%s", cmd, code, got)
		}
	}
}

// TestNoClusterChosen: with no backends file and no flag, the built-in
// default provider is one this build does not ship, and the error says what
// to do. Nothing is contacted.
func TestNoClusterChosen(t *testing.T) {
	dir := project(t, map[string]string{"stack.yaml": goodStack})
	code, _, errOut := run(t, dir, "status")
	if code != ExitError || !strings.Contains(errOut, "-cluster existing") || !strings.Contains(errOut, `"kind"`) {
		t.Errorf("exit %d:\n%s", code, errOut)
	}
	code, _, errOut = run(t, dir, "status", "-cluster=existing")
	if code != ExitError || !strings.Contains(errOut, "no-kubeconfig") {
		t.Errorf("a missing kubeconfig: exit %d:\n%s", code, errOut)
	}
}

func TestTopLevel(t *testing.T) {
	var out, errb bytes.Buffer
	if code := RunCustom(
		t.Context(),
		"",
		nil,
		nil,
		&out,
		&errb,
	); code != ExitUsage ||
		!strings.Contains(out.String()+errb.String(), "Common commands") {
		t.Errorf("no command: exit %d\n%s%s", code, out.String(), errb.String())
	}
	out.Reset()
	if code := RunCustom(
		t.Context(),
		"v9.9.9",
		[]string{"--version"},
		nil,
		&out,
		&errb,
	); code != ExitOK ||
		!strings.Contains(out.String(), "v9.9.9") {
		t.Errorf("--version: exit %d %q", code, out.String())
	}
	out.Reset()
	if code := RunCustom(
		t.Context(),
		"v9.9.9",
		[]string{"version"},
		nil,
		&out,
		&errb,
	); code != ExitOK ||
		out.String() != "k8s-rigging v9.9.9\n" {
		t.Errorf("version: exit %d %q", code, out.String())
	}
}
