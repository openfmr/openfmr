package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/openfmr/openfmr/internal/config"
	"github.com/openfmr/openfmr/internal/database"
	"github.com/openfmr/openfmr/internal/store"
)

func runAccess(ctx context.Context, args []string, out io.Writer) error {
	const help = `Which patients a user or app may reach. The user is the "sub" claim in their tokens.

Usage:
  openfmr access set    -slug clinic -issuer https://login.example.org -user 42 -patients p1,p2
  openfmr access set    -slug clinic -issuer https://login.example.org -user 42 -all-patients
  openfmr access add    -slug clinic -issuer https://login.example.org -user 42 -patients p3
  openfmr access remove -slug clinic -issuer https://login.example.org -user 42 -patients p1
  openfmr access show   -slug clinic -issuer https://login.example.org -user 42

"set" replaces what was there. With -patients "" the user reaches no patients.
`
	if len(args) == 0 || !slices.Contains([]string{"set", "add", "remove", "show"}, args[0]) {
		fmt.Fprint(out, help)
		return errUsage
	}
	flags := flag.NewFlagSet("access "+args[0], flag.ContinueOnError)
	flags.SetOutput(out)
	var key store.AccessKey
	var list string
	var rule store.AccessRule
	flags.StringVar(&key.Tenant, "slug", "", "short name of the tenant")
	flags.StringVar(&key.Issuer, "issuer", "", "address of the login server")
	flags.StringVar(&key.Subject, "user", "", "the user or app: the \"sub\" claim in its tokens")
	if args[0] != "show" {
		flags.StringVar(&list, "patients", "", "patient ids, separated by commas")
	}
	if args[0] == "set" {
		flags.BoolVar(&rule.AllPatients, "all-patients", false, "every patient of the tenant")
	}
	if err := flags.Parse(args[1:]); errors.Is(err, flag.ErrHelp) {
		return nil
	} else if err != nil {
		return errUsage
	}
	if flags.NArg() > 0 { // such as the second patient in "p1, p2"
		fmt.Fprintf(out, "unexpected %q; separate patient ids with commas only\n", flags.Arg(0))
		return errUsage
	}
	given := false
	flags.Visit(func(f *flag.Flag) { given = given || f.Name == "patients" || f.Name == "all-patients" })
	if args[0] != "show" && !given {
		fmt.Fprintln(out, "say which patients")
		return errUsage
	}
	rule.Patients = strings.FieldsFunc(list, func(r rune) bool { return r == ',' || r == ' ' })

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
	case "set":
		err = store.SetAccess(ctx, conn, key, rule)
	case "add":
		err = store.AddAccess(ctx, conn, key, rule.Patients)
	case "remove":
		err = store.RemoveAccess(ctx, conn, key, rule.Patients)
	case "show":
		rule, err := store.ShowAccess(ctx, conn, key)
		switch {
		case errors.Is(err, store.ErrNotFound):
			fmt.Fprintln(out, "no entry; the setting of the login server decides")
		case err != nil:
			return err
		case rule.AllPatients:
			fmt.Fprintln(out, "all patients")
		default:
			fmt.Fprintf(out, "%d patients\n%s", len(rule.Patients), strings.Join(append(rule.Patients, ""), "\n"))
		}
		return nil
	}
	if err == nil {
		fmt.Fprintln(out, "done")
	}
	return err
}
