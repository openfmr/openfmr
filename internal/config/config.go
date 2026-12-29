// Package config reads settings from environment variables.
// Passwords arrive this way so they never appear in the process list.
package config

import (
	"fmt"
	"os"
)

// The settings OpenFMR understands.
const (
	AdminDatabaseURL = "OPENFMR_ADMIN_DATABASE_URL" // optional: lets "migrate" create the roles and database
	OwnerDatabaseURL = "OPENFMR_OWNER_DATABASE_URL" // role openfmr_owner: management commands
	DatabaseURL      = "OPENFMR_DATABASE_URL"       // role openfmr_app: the running server

	// PublicURL is the address clients use, such as https://fhir.example.org.
	PublicURL = "OPENFMR_PUBLIC_URL"
	// Listen is the address the server listens on. The default is only reachable from this computer.
	Listen        = "OPENFMR_LISTEN"
	DefaultListen = "127.0.0.1:8080"

	// The same for the management API, and the login server whose tokens it accepts.
	AdminListen        = "OPENFMR_ADMIN_LISTEN"
	DefaultAdminListen = "127.0.0.1:8081"
	AdminIssuer        = "OPENFMR_ADMIN_ISSUER"
	AdminAudience      = "OPENFMR_ADMIN_AUDIENCE"

	// The FHIR address of a terminology server, and a token for it. Both may be empty.
	TerminologyURL   = "OPENFMR_TERMINOLOGY_URL"
	TerminologyToken = "OPENFMR_TERMINOLOGY_TOKEN"
)

// Require returns a setting, or an error that names it when it is missing.
func Require(name string) (string, error) {
	if v := os.Getenv(name); v != "" {
		return v, nil
	}
	return "", fmt.Errorf("set the environment variable %s", name)
}
