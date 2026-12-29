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

func runTenant(ctx context.Context, args []string, out io.Writer) error {
	const help = `Usage:
  openfmr tenant create -slug clinic -name "City Clinic"
  openfmr tenant create -slug clinic -name "City Clinic" -timezone Asia/Kathmandu
  openfmr tenant add-issuer -slug clinic -issuer https://login.example.org -audience openfmr
  openfmr tenant export     -slug clinic -file clinic.export     save everything about a tenant in a new file
  openfmr tenant restore    -file clinic.export [-slug clinic2]  make a new tenant from such a file

Options of add-issuer. Adding the same issuer again changes only what you name:
  -users listed          its users reach only the patients that "openfmr access" gives them (normal)
  -users all             its users reach every patient, unless "openfmr access" says otherwise
  -patient-claim name    the token claim that holds the patient id for patient/ scopes (normal: patient)
  -team-claim name       the token claim that names the teams of a user, such as groups; "" for none (normal)
`
	if len(args) > 0 && (args[0] == "export" || args[0] == "restore") {
		return runTenantFile(ctx, args, out)
	}
	if len(args) == 0 || (args[0] != "create" && args[0] != "add-issuer") {
		fmt.Fprint(out, help)
		return errUsage
	}
	flags := flag.NewFlagSet("tenant "+args[0], flag.ContinueOnError)
	flags.SetOutput(out)
	slug := flags.String("slug", "", "short name used in the web address")
	var name, zone, issuer, audience, users, claim, teamClaim string
	if args[0] == "create" {
		flags.StringVar(&name, "name", "", "full name")
		flags.StringVar(&zone, "timezone", "UTC", "for dates without a time zone, such as Asia/Kathmandu; it can't be changed later")
	} else {
		flags.StringVar(&issuer, "issuer", "", "address of the OpenID Connect login server")
		flags.StringVar(&audience, "audience", "", "audience its tokens must name")
		flags.StringVar(&users, "users", "", "listed or all: which patients user/ scopes reach")
		flags.StringVar(&claim, "patient-claim", "", "token claim that holds the patient id for patient/ scopes")
		flags.StringVar(&teamClaim, "team-claim", "", "token claim that names the teams of a user")
	}
	if err := flags.Parse(args[1:]); errors.Is(err, flag.ErrHelp) {
		return nil
	} else if err != nil {
		return errUsage
	}
	if users != "" && users != "listed" && users != "all" {
		fmt.Fprintln(out, "-users must be listed or all")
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
		err = store.CreateTenant(ctx, conn, store.TenantInfo{Slug: *slug, Name: name, Timezone: zone})
	} else {
		i := store.IssuerInfo{Issuer: issuer, Audience: audience, Users: users, PatientClaim: claim}
		flags.Visit(func(f *flag.Flag) {
			if f.Name == "team-claim" {
				i.TeamClaim = &teamClaim
			}
		})
		err = store.SetIssuer(ctx, conn, *slug, i)
	}
	if err == nil {
		fmt.Fprintln(out, "done")
	}
	return err
}
