// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"fmt"
	"strings"
)

// DescribeCommand shows what an environment is made of, and where it runs.
type DescribeCommand struct {
	Meta
	opts struct {
		JSON bool `long:"json"`
	}
}

// Synopsis is the one-line description.
func (*DescribeCommand) Synopsis() string { return "Show what an environment is made of" }

// Help is the full help.
func (*DescribeCommand) Help() string {
	return helpText(`
Usage: k8s-rigging describe [options]

  Show the backend the environment runs on, and which layer chose each
  part of it (a flag, a backend, the project or user defaults, or the
  built-in default); then, for each service, the objects that exist for
  it and its addresses inside the cluster. It reads the cluster alone.

Options:

  -json
    Print the description as JSON.

{{general}}

{{backend}}
`)
}

// Run runs the command.
func (c *DescribeCommand) Run(args []string) int {
	rest, ok := c.Parse(cmdDescribe, &c.opts, args)
	if !ok {
		return ExitUsage
	}
	if len(rest) > 0 {
		return c.usage(cmdDescribe, "describe takes no arguments")
	}
	ref, err := c.ref(nil)
	if err != nil {
		return c.fail(err)
	}
	t, err := c.open()
	if err != nil {
		return c.fail(err)
	}
	defer c.release(t)
	d, err := t.engine.Describe(c.ctx, t.session, ref)
	if err != nil {
		return c.fail(err)
	}
	eps, err := t.engine.Endpoints(c.ctx, t.session, ref)
	if err != nil {
		return c.fail(err)
	}
	if c.opts.JSON {
		return c.writeJSON(map[string]any{
			"backend": map[string]any{
				"provider": t.resolved.Provider, "engine": t.resolved.Engine, "backend": t.resolved.Backend,
				"optionLayers": t.resolved.OptionLayers,
			},
			"cluster":   t.session.Cluster(),
			"services":  d.Services,
			"endpoints": eps,
		})
	}
	var b strings.Builder
	for _, l := range backendLines(t.resolved) {
		b.WriteString(l + "\n")
	}
	cl := t.session.Cluster()
	fmt.Fprintf(&b, "cluster           %s %s (ID %s)\n", cl.Provider, cl.Name, cl.ID)
	for _, s := range d.Services {
		fmt.Fprintf(&b, "\n%s:\n", s.Name)
		for _, o := range s.Objects {
			b.WriteString("  " + o + "\n")
		}
		for _, ep := range eps {
			if ep.Service == s.Name {
				b.WriteString("  -> " + ep.URL + "\n")
			}
		}
	}
	c.UI.Output(strings.TrimRight(b.String(), "\n"))
	return ExitOK
}
