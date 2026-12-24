package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/openfmr/openfmr/internal/config"
	"github.com/openfmr/openfmr/internal/database"
)

func runTenant(ctx context.Context, args []string, out io.Writer) error {
	const help = `Usage:
  openfmr tenant create -slug clinic -name "City Clinic"
  openfmr tenant add-issuer -slug clinic -issuer https://login.example.org -audience openfmr
`
	if len(args) == 0 || (args[0] != "create" && args[0] != "add-issuer") {
		fmt.Fprint(out, help)
		return errUsage
	}
	flags := flag.NewFlagSet("tenant "+args[0], flag.ContinueOnError)
	flags.SetOutput(out)
	slug := flags.String("slug", "", "short name used in the web address")
	var name, issuer, audience string
	if args[0] == "create" {
		flags.StringVar(&name, "name", "", "full name")
	} else {
		flags.StringVar(&issuer, "issuer", "", "address of the OpenID Connect login server")
		flags.StringVar(&audience, "audience", "", "audience its tokens must name")
	}
	if err := flags.Parse(args[1:]); errors.Is(err, flag.ErrHelp) {
		return nil
	} else if err != nil {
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
	if args[0] == "create" {
		err = database.CreateTenant(ctx, conn, *slug, name)
	} else {
		err = database.AddIssuer(ctx, conn, *slug, issuer, audience)
	}
	if err == nil {
		fmt.Fprintln(out, "done")
	}
	return err
}
