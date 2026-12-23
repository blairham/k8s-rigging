// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"fmt"
	"slices"
	"strings"

	"github.com/hashicorp/cli"
)

// Reference is docs/cli.md: every command's help, as the binary prints it.
// It is generated, so it cannot drift from the commands: a test fails when
// the file is stale, and `make docs` rewrites it.
func Reference() string {
	cmds := Commands(&Meta{UI: cli.NewMockUi()})
	names := commonCommands()
	var rest []string
	for n := range cmds {
		if !slices.Contains(names, n) {
			rest = append(rest, n)
		}
	}
	slices.Sort(rest)
	names = append(names, rest...)

	var b strings.Builder
	b.WriteString("# Command reference\n\n")
	b.WriteString("<!-- Generated from the commands' own help by `make docs`. Do not edit by hand. -->\n\n")
	b.WriteString("```text\nk8s-rigging <command> [options]\n```\n\n")
	b.WriteString("Options take one dash or two (`-env=web`, `--env=web`). Errors go to standard\n")
	b.WriteString("error. The exit code is 0 on success, 1 on an error, 2 for a wrong command line,\n")
	b.WriteString("and 130 when a second interrupt stops a command at once.\n\n")
	b.WriteString("| Command | What it does |\n| --- | --- |\n")
	for _, n := range names {
		c, err := cmds[n]()
		if err != nil {
			continue
		}
		fmt.Fprintf(&b, "| [`%s`](#%s) | %s |\n", n, n, c.Synopsis())
	}
	for _, n := range names {
		c, err := cmds[n]()
		if err != nil {
			continue
		}
		fmt.Fprintf(&b, "\n## %s\n\n%s.\n\n```text\n%s\n```\n", n, c.Synopsis(), c.Help())
	}
	return b.String()
}
