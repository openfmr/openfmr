package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/openfmr/openfmr/internal/config"
	"github.com/openfmr/openfmr/internal/database"
	"github.com/openfmr/openfmr/internal/store"
)

func runEmergency(ctx context.Context, args []string, out io.Writer) error {
	const help = `Emergency access: who reached a patient outside their teams, and why.

Usage:
  openfmr emergency list   -slug clinic                     those that nobody has reviewed
  openfmr emergency list   -slug clinic -all                all of them
  openfmr emergency review -slug clinic -id ID -note "..."  somebody looked at it
  openfmr emergency end    -slug clinic -id ID              end it at once

Allow it for a team with "openfmr team set ... -emergency-hours 4".
The reasons can hold health information, so protect what this prints.
`
	if len(args) == 0 || !slices.Contains([]string{"list", "review", "end"}, args[0]) {
		fmt.Fprint(out, help)
		return errUsage
	}
	flags := flag.NewFlagSet("emergency "+args[0], flag.ContinueOnError)
	flags.SetOutput(out)
	slug := flags.String("slug", "", "short name of the tenant")
	var id, note string
	var all bool
	if args[0] == "list" {
		flags.BoolVar(&all, "all", false, "also those that were reviewed")
	} else {
		flags.StringVar(&id, "id", "", "which one, as in the list")
	}
	if args[0] == "review" {
		flags.StringVar(&note, "note", "", "what you found")
	}
	if err := flags.Parse(args[1:]); errors.Is(err, flag.ErrHelp) {
		return nil
	} else if err != nil {
		return errUsage
	}
	if flags.NArg() > 0 || args[0] != "list" && id == "" {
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
	switch args[0] {
	case "review":
		err = store.ChangeEmergency(ctx, conn, *slug, id, store.EmergencyChange{Review: &note})
	case "end":
		err = store.ChangeEmergency(ctx, conn, *slug, id, store.EmergencyChange{End: true})
	case "list":
		const page = 500
		for after, first := "", true; ; first = false {
			list, err := store.ListEmergencies(ctx, conn, *slug, all, after, page)
			if err != nil {
				return err
			}
			if first && len(list) == 0 {
				fmt.Fprintln(out, "none")
			}
			for _, e := range list {
				fmt.Fprintf(out, "%s\n  user %s of %s reached patient %s from %s to %s\n  reason: %s\n", e.ID, e.User, e.Issuer, e.Patient,
					e.Started.UTC().Format(time.RFC3339), e.Ends.UTC().Format(time.RFC3339), e.Reason)
				if e.Reviewed != nil {
					fmt.Fprintf(out, "  reviewed by %s: %s\n", e.ReviewedBy, e.Note)
				}
				after = e.ID
			}
			if len(list) < page {
				return nil
			}
		}
	}
	if err == nil {
		fmt.Fprintln(out, "done")
	}
	return err
}
