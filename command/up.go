// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"fmt"

	"github.com/blairham/stack-spec/engine"
)

// UpCommand brings an environment up.
type UpCommand struct {
	Meta
}

// Synopsis is the one-line description.
func (*UpCommand) Synopsis() string { return "Bring an environment up and wait for it to be ready" }

// Help is the full help.
func (*UpCommand) Help() string {
	return helpText(`
Usage: k8s-rigging up [options]

  Bring the stack up as an environment, and return once every service is
  ready and every Job has finished. Running it again changes only what
  changed in the stack, and removes what was dropped from it.

  Progress goes to standard error; the services' addresses inside the
  cluster go to standard output. An interrupt stops at the next step and
  leaves what was applied in place: run up again to finish, or down.

{{general}}

{{backend}}
`)
}

// Run runs the command.
func (c *UpCommand) Run(args []string) int {
	rest, ok := c.Parse(cmdUp, nil, args)
	if !ok {
		return ExitUsage
	}
	if len(rest) > 0 {
		return c.usage(cmdUp, "up takes no arguments")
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
	env, err := t.engine.Up(c.ctx, s, t.session, ref, engine.UpOptions{Events: c.events()})
	if err != nil {
		return c.fail(err)
	}
	for _, ep := range env.Endpoints {
		c.UI.Output(fmt.Sprintf("%s  %s", ep.Service, ep.URL))
	}
	return ExitOK
}
