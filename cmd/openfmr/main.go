// Command openfmr runs and manages an OpenFMR server.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"
	_ "time/tzdata" // tenant time zones must work even where the system has no list of them
)

// A command is one word after "openfmr", such as "openfmr version".
type command struct {
	name    string
	summary string
	run     func(ctx context.Context, args []string, out io.Writer) error
}

var commands = []command{
	{"access", "Choose which patients a user or app may reach", runAccess},
	{"team", "Let a ward or department reach its patients", runTeam},
	{"emergency", "See, review and end emergency access to patients", runEmergency},
	{"admin", "Run the API for managing tenants, logins and access", runAdmin},
	{"audit", "Choose how long to keep audit records, and delete old ones", runAudit},
	{"dev", "Start everything on this computer, for development", runDev},
	{"migrate", "Create or update the database", runMigrate},
	{"package", "Add FHIR packages and choose which a tenant uses", runPackage},
	{"serve", "Run the server", runServe},
	{"tenant", "Create a tenant or register its login server", runTenant},
	{"version", "Show the version", runVersion},
}

// errUsage means the command was typed wrongly. Its explanation is already printed.
var errUsage = errors.New("usage")

func main() {
	// Ctrl+C or a stop signal cancels ctx, which lets the server finish cleanly.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	err := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	switch {
	case errors.Is(err, errUsage):
		os.Exit(2)
	case err != nil:
		fmt.Fprintln(os.Stderr, "openfmr:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out, errOut io.Writer) error {
	if len(args) > 0 {
		for _, c := range commands {
			if c.name == args[0] {
				return c.run(ctx, args[1:], out)
			}
		}
		if args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
			usage(out)
			return nil
		}
		fmt.Fprintf(errOut, "unknown command %q\n\n", args[0])
	}
	usage(errOut)
	return errUsage
}

func usage(w io.Writer) {
	fmt.Fprint(w, "Usage: openfmr <command> [options]\n\nCommands:\n")
	for _, c := range commands {
		fmt.Fprintf(w, "  %-10s %s\n", c.name, c.summary)
	}
}

func runVersion(_ context.Context, _ []string, out io.Writer) error {
	fmt.Fprintln(out, version())
	return nil
}

// release is the version of a published build. The build sets it.
var release string

func version() string {
	if release != "" {
		return release
	}
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		return info.Main.Version
	}
	return "unknown"
}
