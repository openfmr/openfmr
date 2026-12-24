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
)

// Require returns a setting, or an error that names it when it is missing.
func Require(name string) (string, error) {
	if v := os.Getenv(name); v != "" {
		return v, nil
	}
	return "", fmt.Errorf("set the environment variable %s", name)
}
