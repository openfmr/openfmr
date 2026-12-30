package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"strings"

	"github.com/openfmr/openfmr/internal/codelist"
	"github.com/openfmr/openfmr/internal/config"
	"github.com/openfmr/openfmr/internal/database"
	"github.com/openfmr/openfmr/internal/packages"
	"github.com/openfmr/openfmr/internal/store"
)

// list is a flag that can be given several times.
type list []string

func (l *list) String() string     { return strings.Join(*l, " ") }
func (l *list) Set(s string) error { *l = append(*l, s); return nil }

// runCodes saves a code system from the files of its publisher.
func runCodes(ctx context.Context, args []string, out io.Writer) error {
	flags := flag.NewFlagSet("package codes", flag.ContinueOnError)
	flags.SetOutput(out)
	flags.Usage = func() {
		fmt.Fprint(out, `Saves a code system as a package, from the CSV or tab-separated files of its publisher.
Then let an organisation use it with "openfmr package use". You need the right to use the codes.

Usage:
  openfmr package codes -url ADDRESS -code COLUMN [options] NAME@VERSION FILE...

`)
		flags.PrintDefaults()
	}
	system := flags.String("url", "", "the address of the code system, as records name it")
	version := flags.String("system-version", "", "its version as records name it, if that is not VERSION")
	var codes, ups codelist.Table
	var files, only, upOnly list
	flags.StringVar(&codes.Code, "code", "", "the column with the code")
	flags.StringVar(&codes.Text, "display", "", "the column with its text")
	flags.StringVar(&codes.Up, "parent", "", "the column with the code that is one step wider")
	flags.Var(&only, "only", "COLUMN=VALUE: use only such lines; can be repeated")
	flags.Var(&files, "parents-file", "a file of its own that says which code is wider than which; can be repeated")
	flags.StringVar(&ups.Code, "parents-code", "", "its column with the code")
	flags.StringVar(&ups.Up, "parents-parent", "", "its column with the code that is one step wider")
	flags.Var(&upOnly, "parents-only", "COLUMN=VALUE: use only such lines of it; can be repeated")
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		return nil
	} else if err != nil {
		return errUsage
	}
	if *system == "" || codes.Code == "" || flags.NArg() < 2 {
		flags.Usage()
		return errUsage
	}
	if u, err := url.Parse(*system); err != nil || u.Scheme == "" || strings.ContainsAny(*system, "| ") {
		return fmt.Errorf("%q must be the address of a code system, such as http://loinc.org", *system)
	}
	id, err := packages.ParseID(flags.Arg(0))
	if err != nil {
		return err
	}
	if *version == "" {
		*version = id.Version
	}
	codes.Files, ups.Files = flags.Args()[1:], files
	if codes.Only, err = conditions(only); err != nil {
		return err
	}
	if ups.Only, err = conditions(upOnly); err != nil {
		return err
	}
	entries, err := codelist.Read(codes, ups)
	if err != nil {
		return err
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
	added, err := store.AddCodes(ctx, conn, store.CodeList{ID: id, URL: *system, SystemVersion: *version, Codes: entries})
	if err != nil {
		return err
	}
	if !added {
		fmt.Fprintf(out, "%s was added before\n", id)
		return nil
	}
	fmt.Fprintf(out, "%s added, with %d codes of %s\n", id, len(entries), *system)
	return nil
}

func conditions(list []string) (map[string]string, error) {
	all := map[string]string{}
	for _, s := range list {
		column, value, ok := strings.Cut(s, "=")
		if _, twice := all[column]; !ok || column == "" || twice {
			return nil, fmt.Errorf("%q must be COLUMN=VALUE, once for each column", s)
		}
		all[column] = value
	}
	return all, nil
}
