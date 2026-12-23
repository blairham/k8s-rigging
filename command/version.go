// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

// VersionCommand prints the version.
type VersionCommand struct {
	Meta
}

// Synopsis is the one-line description.
func (*VersionCommand) Synopsis() string { return "Print the version" }

// Help is the full help.
func (*VersionCommand) Help() string {
	return helpText(`
Usage: k8s-rigging version

  Print k8s-rigging's version. It is the same as k8s-rigging -version.
`)
}

// Run runs the command.
func (c *VersionCommand) Run(args []string) int {
	if len(args) > 0 {
		return c.usage(cmdVersion, "version takes no arguments")
	}
	c.UI.Output(Name + " " + c.version)
	return ExitOK
}
