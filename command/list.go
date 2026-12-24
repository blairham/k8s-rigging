// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"strings"

	"github.com/blairham/k8s-rigging/inspect"
)

// ListCommand lists the environments on a cluster.
type ListCommand struct {
	Meta
	opts struct {
		JSON bool `long:"json"`
	}
}

// Synopsis is the one-line description.
func (*ListCommand) Synopsis() string { return "List the environments on the cluster" }

// Help is the full help.
func (*ListCommand) Help() string {
	return helpText(`
Usage: k8s-rigging list [options]

  List every environment on the cluster, from the cluster alone: no stack
  file is read. Each has a health: healthy, degraded (something failing or
  not ready yet), paused (scaled to zero), residue (a namespace with no
  workloads left), terminating, or unknown (it could not be read).

Options:

  -json
    Print the environments as JSON.

{{general}}

{{backend}}
`)
}

// listRow is one environment as list prints it in JSON.
type listRow struct {
	Name      string   `json:"name"`
	Owner     string   `json:"owner,omitempty"`
	Namespace string   `json:"namespace"`
	Health    string   `json:"health"`
	Services  []string `json:"services"`
}

// Run runs the command.
func (c *ListCommand) Run(args []string) int {
	rest, ok := c.Parse(cmdList, &c.opts, args)
	if !ok {
		return ExitUsage
	}
	if len(rest) > 0 {
		return c.usage(cmdList, "list takes no arguments")
	}
	t, err := c.open()
	if err != nil {
		return c.fail(err)
	}
	defer c.release(t)
	envs, err := t.engine.List(c.ctx, t.session, inspect.Options{})
	rows := make([]listRow, 0, len(envs))
	for _, e := range envs {
		r := listRow{
			Name:      e.Env.Name,
			Owner:     e.Env.Owner,
			Namespace: e.Namespace,
			Health:    string(e.Health),
			Services:  []string{},
		}
		for _, s := range e.Services {
			r.Services = append(r.Services, s.Name)
		}
		rows = append(rows, r)
	}
	if err != nil && len(rows) == 0 {
		return c.fail(err)
	}
	if c.opts.JSON {
		if jc := c.writeJSON(rows); jc != ExitOK {
			return jc
		}
		return c.fail(err) // some could not be read: say so, after what could
	}
	lines := make([]string, 0, len(rows))
	for _, r := range rows {
		lines = append(
			lines,
			strings.Join([]string{r.Name, r.Owner, r.Namespace, r.Health, strings.Join(r.Services, ",")}, "\t"),
		)
	}
	if code := c.table("NAME\tOWNER\tNAMESPACE\tHEALTH\tSERVICES", lines); code != ExitOK {
		return code
	}
	return c.fail(err)
}
