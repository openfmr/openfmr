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

func runTeam(ctx context.Context, args []string, out io.Writer) error {
	const help = `Teams, such as a ward. Their members reach the patients of the team.

Usage:
  openfmr team set    -slug clinic -team ward-3 -visit Location/ward-3 -keep-days 7
  openfmr team add    -slug clinic -team ward-3 -issuer https://login.example.org -users 42,43
  openfmr team remove -slug clinic -team ward-3 -patients p1
  openfmr team show   -slug clinic -team ward-3
  openfmr team delete -slug clinic -team ward-3
  openfmr team list   -slug clinic

"set" makes a team or replaces its rule. Users and patients who were added stay. Its options:
  -organization Organization/a,...   patients who belong to it
  -visit Location/b,Organization/c   patients with a visit there that has not ended
  -care-team Organization/d,...      patients with an active care team of it
  -keep-days n                       how long after that has ended the team still reaches them (normal: 0)
  -new-patients                      members may register patients, who then join the team
  -emergency-hours n                 members may reach any patient for so long, if they give a reason (normal: 0, not at all)
`
	if len(args) == 0 || !slices.Contains([]string{"set", "add", "remove", "show", "delete", "list"}, args[0]) {
		fmt.Fprint(out, help)
		return errUsage
	}
	flags := flag.NewFlagSet("team "+args[0], flag.ContinueOnError)
	flags.SetOutput(out)
	slug := flags.String("slug", "", "short name of the tenant")
	var name, organization, visit, careTeam, issuer, users, patients string
	var rule store.TeamRule
	if args[0] != "list" {
		flags.StringVar(&name, "team", "", "name of the team")
	}
	switch args[0] {
	case "set":
		flags.StringVar(&organization, "organization", "", "patients who belong to these organisations")
		flags.StringVar(&visit, "visit", "", "patients with a visit at these places or organisations")
		flags.StringVar(&careTeam, "care-team", "", "patients with an active care team of these organisations")
		flags.IntVar(&rule.KeepDays, "keep-days", 0, "how long after that has ended the team still reaches them")
		flags.IntVar(&rule.EmergencyHours, "emergency-hours", 0, "for how long members may reach any patient, with a reason")
		flags.BoolVar(&rule.NewPatients, "new-patients", false, "members may register patients")
	case "add", "remove":
		flags.StringVar(&issuer, "issuer", "", "address of the login server of the users")
		flags.StringVar(&users, "users", "", "users: the \"sub\" claims in their tokens, separated by commas")
		flags.StringVar(&patients, "patients", "", "patient ids, separated by commas")
	}
	if err := flags.Parse(args[1:]); errors.Is(err, flag.ErrHelp) {
		return nil
	} else if err != nil {
		return errUsage
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(out, "unexpected %q; separate names with commas only\n", flags.Arg(0))
		return errUsage
	}
	split := func(s string) []string {
		return strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' })
	}
	rule.Organization, rule.Visit, rule.CareTeam = split(organization), split(visit), split(careTeam)
	var list []store.TeamUser
	for _, u := range split(users) {
		list = append(list, store.TeamUser{Issuer: issuer, User: u})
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
	case "set":
		err = store.SetTeam(ctx, conn, *slug, name, rule)
	case "add":
		err = store.ChangeTeam(ctx, conn, *slug, name, store.TeamChange{AddUsers: list, AddPatients: split(patients)})
	case "remove":
		err = store.ChangeTeam(ctx, conn, *slug, name, store.TeamChange{RemoveUsers: list, RemovePatients: split(patients)})
	case "delete":
		err = store.DeleteTeam(ctx, conn, *slug, name)
	case "list":
		teams, err := store.ListTeams(ctx, conn, *slug)
		for _, t := range teams {
			fmt.Fprintf(out, "%s: %d users and %d patients on its lists%s\n", t.Name, t.Users, t.Patients, describe(t.TeamRule))
		}
		return err
	case "show":
		t, err := store.ShowTeam(ctx, conn, *slug, name)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "%s%s\n%d users on its list\n", t.Name, describe(t.TeamRule), len(t.Users))
		for _, u := range t.Users {
			fmt.Fprintln(out, "  "+u.User+" of "+u.Issuer)
		}
		fmt.Fprintf(out, "%d patients on its list\n", len(t.Patients))
		for _, p := range t.Patients {
			fmt.Fprintln(out, "  "+p)
		}
		return nil
	}
	if err == nil {
		fmt.Fprintln(out, "done")
	}
	return err
}

func describe(r store.TeamRule) (s string) {
	for _, x := range []struct {
		name string
		list []string
	}{{"patients of", r.Organization}, {"visits at", r.Visit}, {"care teams of", r.CareTeam}} {
		if len(x.list) > 0 {
			s += "; " + x.name + " " + strings.Join(x.list, ", ")
		}
	}
	if r.KeepDays > 0 {
		s += fmt.Sprintf("; kept for %d days", r.KeepDays)
	}
	if r.EmergencyHours > 0 {
		s += fmt.Sprintf("; emergency access for %d hours", r.EmergencyHours)
	}
	if r.NewPatients {
		s += "; may register patients"
	}
	return s
}
