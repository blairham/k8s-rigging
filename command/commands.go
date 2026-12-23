// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package command is the k8s-rigging command line, in Nomad's layout: one
// type and file per command, each embedding Meta, gathered by Commands into
// a hashicorp/cli factory, with options parsed by jessevdk/go-flags and help
// written by hand. It is built only on the library's public packages.
//
// This is the one package, with cmd/, that touches the process: it reads
// the environment, the working directory and the standard streams, maps
// signals to cancellation, and turns errors into exit codes.
package command

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime/debug"
	"slices"
	"strings"
	"syscall"

	"github.com/hashicorp/cli"
)

// Name is the command's name.
const Name = "k8s-rigging"

// The exit codes.
const (
	// ExitOK means the command did what it was asked.
	ExitOK = 0
	// ExitError means it failed; the error is on standard error.
	ExitError = 1
	// ExitUsage means the command line was wrong.
	ExitUsage = 2
	// ExitInterrupted means a second interrupt stopped it at once.
	ExitInterrupted = 130
)

// Command names, shared by the factory, the help and the reference.
const (
	cmdValidate = "validate"
	cmdPlan     = "plan"
	cmdUp       = "up"
	cmdDown     = "down"
	cmdList     = "list"
	cmdStatus   = "status"
	cmdDescribe = "describe"
	cmdVersion  = "version"
)

// commonCommands lead the top-level help, in the order a session uses them.
func commonCommands() []string {
	return []string{cmdValidate, cmdPlan, cmdUp, cmdStatus, cmdDown}
}

// Commands returns every command by name.
func Commands(meta *Meta) map[string]cli.CommandFactory {
	m := func() Meta { return *meta }
	return map[string]cli.CommandFactory{
		cmdValidate: func() (cli.Command, error) { return &ValidateCommand{Meta: m()}, nil },
		cmdPlan:     func() (cli.Command, error) { return &PlanCommand{Meta: m()}, nil },
		cmdUp:       func() (cli.Command, error) { return &UpCommand{Meta: m()}, nil },
		cmdDown:     func() (cli.Command, error) { return &DownCommand{Meta: m()}, nil },
		cmdList:     func() (cli.Command, error) { return &ListCommand{Meta: m()}, nil },
		cmdStatus:   func() (cli.Command, error) { return &StatusCommand{Meta: m()}, nil },
		cmdDescribe: func() (cli.Command, error) { return &DescribeCommand{Meta: m()}, nil },
		cmdVersion:  func() (cli.Command, error) { return &VersionCommand{Meta: m()}, nil },
	}
}

// Run runs the command line with the process's streams, and returns the
// exit code. version is what the build stamped; empty means the module's
// version from the build information.
//
// The first SIGINT or SIGTERM cancels the command, which stops at its next
// step and says so; a second one exits at once.
func Run(version string, args []string) int {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sig := make(chan os.Signal, 2)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sig)
	go func() {
		if _, ok := <-sig; !ok {
			return
		}
		fmt.Fprintln(
			os.Stderr,
			"Interrupted: stopping. Interrupt again to quit at once.",
		) //nolint:errcheck // nowhere else to say it
		cancel()
		if _, ok := <-sig; ok {
			os.Exit(ExitInterrupted)
		}
	}()
	return RunCustom(ctx, version, args, os.Stdin, os.Stdout, os.Stderr)
}

// RunCustom runs the command line with the given context and streams.
// Tests use it.
func RunCustom(ctx context.Context, version string, args []string, in io.Reader, out, errOut io.Writer) int {
	if version == "" {
		version = buildVersion()
	}
	meta := &Meta{
		UI:      &cli.BasicUi{Reader: in, Writer: out, ErrorWriter: errOut},
		Out:     out,
		Err:     errOut,
		ctx:     ctx,
		version: version,
	}
	c := &cli.CLI{
		Name:        Name,
		Version:     version,
		Args:        normalizeArgs(args),
		Commands:    Commands(meta),
		HelpFunc:    help,
		HelpWriter:  out,
		ErrorWriter: errOut,
	}
	code, err := c.Run()
	if err != nil {
		meta.UI.Error("Error: " + err.Error())
		return ExitError
	}
	if code == 127 { // hashicorp/cli's code for no command, after the help
		return ExitUsage
	}
	return code
}

// normalizeArgs lets the CLI's own -version and -help be spelled with two
// dashes too.
func normalizeArgs(args []string) []string {
	if len(args) > 0 && (args[0] == "--version" || args[0] == "--help") {
		return append([]string{args[0][1:]}, args[1:]...)
	}
	return args
}

// buildVersion is the module's version from the build information: the
// tag for a tagged build or `go install ...@vX.Y.Z`, else "dev".
func buildVersion() string {
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return bi.Main.Version
	}
	return "dev"
}

// help is the top-level help: the common commands first, then the rest.
func help(commands map[string]cli.CommandFactory) string {
	var b strings.Builder
	b.WriteString("Usage: k8s-rigging [-version] [-help] <command> [options] [args]\n\n")
	b.WriteString("Run a multi-service development environment on Kubernetes from one stack file.\n")
	common := commonCommands()
	var other []string
	for n := range commands {
		if !slices.Contains(common, n) {
			other = append(other, n)
		}
	}
	slices.Sort(other)
	list := func(title string, names []string) {
		width := 0
		for _, n := range names {
			width = max(width, len(n))
		}
		b.WriteString("\n" + title + ":\n")
		for _, n := range names {
			c, err := commands[n]()
			if err != nil {
				continue
			}
			fmt.Fprintf(&b, "    %-*s    %s\n", width, n, c.Synopsis())
		}
	}
	list("Common commands", common)
	list("Other commands", other)
	b.WriteString("\nEvery command takes the general and backend options;\n'k8s-rigging <command> -help' shows them.\n")
	return b.String()
}
