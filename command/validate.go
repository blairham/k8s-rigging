// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/blairham/stack-spec/backends"
)

// ValidateCommand checks a stack, and the backends files, without a
// cluster.
type ValidateCommand struct {
	Meta
}

// Synopsis is the one-line description.
func (*ValidateCommand) Synopsis() string { return "Check a stack file without a cluster" }

// Help is the full help.
func (*ValidateCommand) Help() string {
	return helpText(`
Usage: k8s-rigging validate [options]

  Check the stack: the model, then its kubernetes: blocks, as the engine
  would before running it. When a backends.yaml is present, or a backend
  option is given, the backend is checked too. Nothing is contacted:
  validate needs no cluster.

  Every problem is reported, located by file, line and column. The exit
  code is 0 when there are none.

{{general}}

{{backend}}
`)
}

// Run runs the command.
func (c *ValidateCommand) Run(args []string) int {
	rest, ok := c.Parse(cmdValidate, nil, args)
	if !ok {
		return ExitUsage
	}
	if len(rest) > 0 {
		return c.usage(cmdValidate, "validate takes no arguments")
	}
	s, err := c.loadStack()
	if err != nil {
		return c.fail(err)
	}
	eng, err := c.engine(&backends.Resolved{Engine: backends.Value[string]{Value: "k8s-rigging"}})
	if err != nil {
		return c.fail(err)
	}
	if err := eng.Check(c.ctx, s, nil); err != nil {
		return c.fail(err)
	}
	if c.backendGiven() {
		if _, err := c.resolve(); err != nil {
			return c.fail(err)
		}
	}
	c.UI.Output(fmt.Sprintf("The stack %q is valid.", s.Name))
	return ExitOK
}

// backendGiven reports whether a backend option was given or a project
// backends file exists.
func (c *ValidateCommand) backendGiven() bool {
	f := c.backend
	if f != nil && (f.Backend != "" || f.Cluster != "" || f.Engine != "" || f.VCluster || f.NoVCluster) {
		return true
	}
	dir, err := c.dir()
	if err != nil {
		return true
	}
	_, err = os.Stat(filepath.Join(dir, backends.FileName()))
	return !errors.Is(err, os.ErrNotExist)
}
