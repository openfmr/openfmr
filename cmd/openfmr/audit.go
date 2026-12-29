package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/openfmr/openfmr/internal/config"
	"github.com/openfmr/openfmr/internal/database"
	"github.com/openfmr/openfmr/internal/store"
)

func runAudit(ctx context.Context, args []string, out io.Writer) error {
	const help = `How long to keep the records of who did what. Normally they are kept for ever.

Usage:
  openfmr audit keep -slug clinic -days 3650   keep those of a tenant for this many days
  openfmr audit keep -slug clinic -days 0      keep them for ever
  openfmr audit clean                          delete those that are older, of every tenant

Only "clean" deletes anything. Run it once a day. Ask first how long your law requires.
`
	if len(args) == 0 || (args[0] != "keep" && args[0] != "clean") {
		fmt.Fprint(out, help)
		return errUsage
	}
	flags := flag.NewFlagSet("audit "+args[0], flag.ContinueOnError)
	flags.SetOutput(out)
	slug, days := "", -1
	if args[0] == "keep" {
		flags.StringVar(&slug, "slug", "", "short name of the tenant")
		flags.IntVar(&days, "days", -1, "how many days; 0 means for ever")
	}
	if err := flags.Parse(args[1:]); errors.Is(err, flag.ErrHelp) {
		return nil
	} else if err != nil {
		return errUsage
	}
	if flags.NArg() > 0 || args[0] == "keep" && (slug == "" || days < 0) {
		fmt.Fprint(out, help)
		return errUsage
	}
	ownerURL, err := config.Require(config.OwnerDatabaseURL)
	if err != nil {
		return err
	}
	conn, err := database.ConnectOwner(ctx, ownerURL)
	if err != nil {
		return err
	}
	defer conn.Close(context.WithoutCancel(ctx))
	if args[0] == "keep" {
		if err := store.KeepAudit(ctx, conn, slug, days); err != nil {
			return err
		}
		fmt.Fprintln(out, "done")
		return nil
	}
	done, err := store.CleanAudit(ctx, conn)
	for _, c := range done {
		fmt.Fprintf(out, "%s: deleted %d\n", c.Slug, c.Deleted)
	}
	if err == nil && len(done) == 0 {
		fmt.Fprintln(out, "every tenant keeps its audit records for ever")
	}
	return err
}
