// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"fmt"
)

// StatusCommand shows each service's state.
type StatusCommand struct {
	Meta
	opts struct {
		JSON bool `long:"json"`
	}
}

// Synopsis is the one-line description.
func (*StatusCommand) Synopsis() string { return "Show the state of each service" }

// Help is the full help.
func (*StatusCommand) Help() string {
	return helpText(`
Usage: k8s-rigging status [options]

  Show each service's state (pending, running, ready, failed or
  completed), its ready and desired replicas, and what it is waiting for.
  It reads the cluster alone, so it needs no stack file when -env is
  given. An environment that does not exist is an error.

Options:

  -json
    Print the status as JSON.

{{general}}

{{backend}}
`)
}

// Run runs the command.
func (c *StatusCommand) Run(args []string) int {
	rest, ok := c.Parse(cmdStatus, &c.opts, args)
	if !ok {
		return ExitUsage
	}
	if len(rest) > 0 {
		return c.usage(cmdStatus, "status takes no arguments")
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
	st, err := t.engine.Status(c.ctx, t.session, ref)
	if err != nil {
		return c.fail(err)
	}
	if c.opts.JSON {
		return c.writeJSON(st)
	}
	lines := make([]string, 0, len(st.Services))
	for _, s := range st.Services {
		lines = append(lines, fmt.Sprintf("%s\t%s\t%d/%d\t%s", s.Name, s.State, s.Ready, s.Replicas, s.Message))
	}
	return c.table("SERVICE\tSTATE\tREADY\tMESSAGE", lines)
}
