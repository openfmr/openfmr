package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/openfmr/openfmr/internal/config"
	"github.com/openfmr/openfmr/internal/database"
	"github.com/openfmr/openfmr/internal/store"
)

// runTenantFile is "tenant export" and "tenant restore".
func runTenantFile(ctx context.Context, args []string, out io.Writer) (err error) {
	flags := flag.NewFlagSet("tenant "+args[0], flag.ContinueOnError)
	flags.SetOutput(out)
	slug := flags.String("slug", "", "short name of the tenant; for restore, a new one if it should differ")
	path := flags.String("file", "", "the file, or - for standard input and output")
	if err := flags.Parse(args[1:]); errors.Is(err, flag.ErrHelp) {
		return nil
	} else if err != nil {
		return errUsage
	}
	export := args[0] == "export"
	if *path == "" || export && *slug == "" || flags.NArg() > 0 {
		fmt.Fprintln(out, "name the -file, and for an export the -slug of the tenant")
		return errUsage
	}
	ownerURL, err := config.Require(config.OwnerDatabaseURL)
	if err != nil {
		return err
	}
	publicURL, err := config.Require(config.PublicURL) // records can contain it
	if err != nil {
		return err
	}
	conn, err := database.ConnectOwner(ctx, ownerURL)
	if err != nil {
		return err
	}
	defer conn.Close(context.WithoutCancel(ctx))

	if export {
		if *path == "-" {
			_, err := store.ExportTenant(ctx, conn, *slug, publicURL, out)
			return err
		}
		// Only the current user may read it, and an existing file is never replaced.
		f, err := os.OpenFile(*path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		n, err := store.ExportTenant(ctx, conn, *slug, publicURL, f)
		if err == nil {
			err = f.Sync()
		}
		if err = errors.Join(err, f.Close()); err != nil {
			return errors.Join(err, os.Remove(*path))
		}
		fmt.Fprintf(out, "exported %s\nThe file holds patient data and is not encrypted. Keep it safe.\n", counts(n))
		return nil
	}

	in := os.Stdin
	if *path != "-" {
		if in, err = os.Open(*path); err != nil {
			return err
		}
		defer in.Close()
	}
	r, err := store.RestoreTenant(ctx, conn, in, *slug, publicURL)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "restored %s as %q\n", counts(r.ExportCounts), r.Slug)
	if r.OldLinks > 0 {
		fmt.Fprintf(out, "%d versions contain full links to %s. These still point there, so the restored records are not found by them.\nTo keep them working, restore under the same name and OPENFMR_PUBLIC_URL.\n", r.OldLinks, r.OldAddress)
	}
	return nil
}

func counts(n store.ExportCounts) string {
	return fmt.Sprintf("%d records in %d versions, %d access rules, %d teams and %d audit records", n.Records, n.Versions, n.Users, n.Teams, n.Events)
}
