// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"github.com/blairham/stack-spec/engine"
)

// DownCommand removes an environment.
type DownCommand struct {
	Meta
}

// Synopsis is the one-line description.
func (*DownCommand) Synopsis() string { return "Remove an environment" }

// Help is the full help.
func (*DownCommand) Help() string {
	return helpText(`
Usage: k8s-rigging down [options]

  Remove the environment and everything it made, and wait for its
  namespace to go. Removal goes by the environment's labels, read from the
  cluster, so it needs no stack file when -env is given, and it never
  touches what the environment did not create. Removing an environment
  that does not exist succeeds.

{{general}}

{{backend}}
`)
}

// Run runs the command.
func (c *DownCommand) Run(args []string) int {
	rest, ok := c.Parse(cmdDown, nil, args)
	if !ok {
		return ExitUsage
	}
	if len(rest) > 0 {
		return c.usage(cmdDown, "down takes no arguments")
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
	return c.fail(t.engine.Down(c.ctx, t.session, ref, engine.DownOptions{Events: c.events()}))
}
