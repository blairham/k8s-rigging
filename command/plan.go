// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"fmt"
	"strings"

	"github.com/blairham/k8s-rigging/identity"
	"github.com/blairham/k8s-rigging/render"
)

// PlanCommand shows what up would make, changing nothing.
type PlanCommand struct {
	Meta
	opts struct {
		JSON bool `long:"json"`
	}
}

// Synopsis is the one-line description.
func (*PlanCommand) Synopsis() string { return "Show what up would make, changing nothing" }

// Help is the full help.
func (*PlanCommand) Help() string {
	return helpText(`
Usage: k8s-rigging plan [options]

  Show every object up would apply, by scope and level, and every Secret
  it would make, with fingerprints in place of values. plan reads the
  cluster (its ID, its capabilities and the Secrets already there) and
  never changes it.

Options:

  -json
    Print the plan as JSON.

{{general}}

{{backend}}
`)
}

// Run runs the command.
func (c *PlanCommand) Run(args []string) int {
	rest, ok := c.Parse(cmdPlan, &c.opts, args)
	if !ok {
		return ExitUsage
	}
	if len(rest) > 0 {
		return c.usage(cmdPlan, "plan takes no arguments")
	}
	s, err := c.loadStack()
	if err != nil {
		return c.fail(err)
	}
	ref, err := c.ref(s)
	if err != nil {
		return c.fail(err)
	}
	t, err := c.open()
	if err != nil {
		return c.fail(err)
	}
	defer c.release(t)
	p, err := t.engine.Plan(c.ctx, s, t.session, ref)
	if err != nil {
		return c.fail(err)
	}
	if c.opts.JSON {
		return c.writeJSON(map[string]any{"objects": p.Render, "secrets": p.Secrets})
	}
	var b strings.Builder
	for _, l := range backendLines(t.resolved) {
		b.WriteString(l + "\n")
	}
	fmt.Fprintf(&b, "environment       %s in namespace %s\n", ref.Name, p.Render.Namespace())
	for _, scope := range []identity.Scope{identity.ScopeWorkload, identity.ScopeHost} {
		writeUnits(&b, scope, p.Render.Units(scope))
	}
	b.WriteString("\nSecrets:\n")
	if len(p.Secrets.Infos()) == 0 {
		b.WriteString("  (none)\n")
	}
	for _, line := range strings.Split(strings.TrimSpace(p.Secrets.String()), "\n") {
		if line != "" {
			b.WriteString("  " + line + "\n")
		}
	}
	c.UI.Output(strings.TrimRight(b.String(), "\n"))
	return ExitOK
}

func writeUnits(b *strings.Builder, scope identity.Scope, units []render.Unit) {
	if len(units) == 0 {
		return
	}
	fmt.Fprintf(b, "\n%s scope:\n", scope)
	for _, u := range units {
		fmt.Fprintf(b, "  level %d  %s  (ready when: %s)\n", u.Level(), u.Name(), u.Readiness())
		for _, o := range u.Objects() {
			name := o.GetName()
			if ns := o.GetNamespace(); ns != "" {
				name = ns + "/" + name
			}
			fmt.Fprintf(b, "    %s %s\n", o.GetKind(), name)
		}
	}
}
