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
	"github.com/openfmr/openfmr/internal/packages"
	"github.com/openfmr/openfmr/internal/store"
)

func runPackage(ctx context.Context, args []string, out io.Writer) error {
	if len(args) > 0 && args[0] == "codes" {
		return runCodes(ctx, args[1:], out)
	}
	const help = `FHIR packages with profiles and code lists, such as those a country publishes.

Usage:
  openfmr package add  ips.tgz terminology.tgz              save packages from files
  openfmr package codes -url http://loinc.org -code LOINC_NUM loinc@2.80 Loinc.csv
                                                            save a code system from its publisher's file;
                                                            "openfmr package codes" alone explains it
  openfmr package use  -slug clinic hl7.fhir.uv.ips@1.1.0   let a tenant use one, and all it depends on
  openfmr package stop -slug clinic hl7.fhir.uv.ips@1.1.0   undo "use"
  openfmr package check -slug clinic -errors refuse         do not save records that break a profile they name
  openfmr package check -slug clinic -errors allow          save them all the same (normal)
  openfmr package follow -slug clinic http://example.org/CapabilityStatement/server
                                                            say in /metadata that it follows this definition of
                                                            a server. OpenFMR can't check that, so test it first
  openfmr package follow -slug clinic                       show those it follows
  openfmr package follow -slug clinic -none                 say so no longer
  openfmr package metadata -slug clinic -show everyone      show in /metadata what the packages define and what it
                                                            follows, also without a token. Then anybody can see
                                                            that this tenant exists
  openfmr package metadata -slug clinic -show callers       show them only to callers with a token (normal)
  openfmr package list                                      show every package
  openfmr package list -slug clinic                         show those a tenant uses
  openfmr package search -slug clinic                       show what a tenant can search by because of them

"add" stops when something that a package depends on is missing. With -allow-missing it goes on,
and "list" shows what is missing.
`
	if len(args) == 0 || !slices.Contains([]string{"add", "use", "stop", "check", "follow", "metadata", "list", "search"}, args[0]) {
		fmt.Fprint(out, help)
		return errUsage
	}
	flags := flag.NewFlagSet("package "+args[0], flag.ContinueOnError)
	flags.SetOutput(out)
	var slug, onError, show string
	var allowMissing, none bool
	if args[0] == "add" {
		flags.BoolVar(&allowMissing, "allow-missing", false, "go on without packages that these depend on")
	} else {
		flags.StringVar(&slug, "slug", "", "short name of the tenant")
	}
	if args[0] == "check" {
		flags.StringVar(&onError, "errors", "", "refuse or allow: what to do with a record that breaks a profile")
	}
	if args[0] == "metadata" {
		flags.StringVar(&show, "show", "", "everyone or callers: who sees what is special about this tenant")
	}
	if args[0] == "follow" {
		flags.BoolVar(&none, "none", false, "follow no definition any more")
	}
	if err := flags.Parse(args[1:]); errors.Is(err, flag.ErrHelp) {
		return nil
	} else if err != nil {
		return errUsage
	}
	var files []*packages.File
	var id packages.ID
	var err error
	switch n := flags.NArg(); {
	case args[0] == "add" && n > 0:
		for _, path := range flags.Args() {
			f, err := packages.Open(path)
			if err != nil {
				return err
			}
			files = append(files, f)
		}
	case args[0] == "list" && n == 0:
	case args[0] == "metadata" && n == 0 && slug != "" && (show == "everyone" || show == "callers"):
	case args[0] == "follow" && slug != "" && !(none && n > 0):
	case args[0] == "search" && n == 0 && slug != "":
	case args[0] == "check" && n == 0 && slug != "" && (onError == "refuse" || onError == "allow"):
	case (args[0] == "use" || args[0] == "stop") && n == 1 && slug != "":
		if id, err = packages.ParseID(flags.Arg(0)); err != nil {
			return err
		}
	default:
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
	case "add":
		added, err := store.AddPackages(ctx, conn, files, allowMissing)
		var missing *store.MissingError
		if errors.As(err, &missing) {
			return fmt.Errorf("nothing was added, because %w\nAdd their files too, or use -allow-missing", err)
		} else if err != nil {
			return err
		}
		for _, a := range added {
			if a.Already {
				if a.Definitions > 0 {
					fmt.Fprintf(out, "%s was added before; now also its %d search parameters\n", a.ID, a.Definitions)
					continue
				}
				fmt.Fprintf(out, "%s was added before\n", a.ID)
				continue
			}
			fmt.Fprintf(out, "%s added, with %d definitions\n", a.ID, a.Definitions)
			for _, s := range a.Skipped {
				fmt.Fprintf(out, "  skipped: %s\n", s)
			}
			for _, d := range a.Missing {
				fmt.Fprintf(out, "  missing: %s\n", d)
			}
		}
		return nil
	case "use":
		err = store.UsePackage(ctx, conn, slug, id)
	case "stop":
		err = store.StopPackage(ctx, conn, slug, id)
	case "check":
		err = store.RefuseProfileErrors(ctx, conn, slug, onError == "refuse")
	case "metadata":
		public := show == "everyone"
		err = store.ChangeTenant(ctx, conn, slug, store.TenantChange{PublicMetadata: &public})
	case "follow":
		if flags.NArg() == 0 && !none {
			t, err := store.ShowTenant(ctx, conn, slug)
			if err != nil {
				return err
			}
			if len(t.Follows) == 0 {
				fmt.Fprintln(out, "none")
			}
			for _, one := range t.Follows {
				fmt.Fprintln(out, one)
			}
			return nil
		}
		list := append([]string{}, flags.Args()...)
		err = store.ChangeTenant(ctx, conn, slug, store.TenantChange{Follows: &list})
	case "search":
		list, err := store.ListOwnSearch(ctx, conn, slug)
		if err != nil {
			return err
		}
		if len(list) == 0 {
			fmt.Fprintln(out, "nothing besides what FHIR defines")
		}
		for _, p := range list {
			fmt.Fprintf(out, "%s?%s (%s): %s\n", p.Type, p.Code, p.Kind, p.Status)
			if p.Problem != "" {
				fmt.Fprintf(out, "  %s\n", p.Problem)
			}
		}
		return nil
	case "list":
		list, err := store.ListPackages(ctx, conn, slug)
		if err != nil {
			return err
		}
		if len(list) == 0 {
			fmt.Fprintln(out, "no packages")
		}
		for _, p := range list {
			why := ""
			if slug != "" && !p.Chosen {
				why = ", needed by another package"
			}
			fmt.Fprintf(out, "%s@%s (%d definitions%s)\n", p.Name, p.Version, p.Definitions, why)
			if len(p.Missing) > 0 {
				fmt.Fprintf(out, "  missing: %s\n", strings.Join(p.Missing, ", "))
			}
		}
		return nil
	}
	if err == nil {
		fmt.Fprintln(out, "done")
	}
	return err
}
