package main

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/openfmr/openfmr/internal/config"
	"github.com/openfmr/openfmr/internal/database"
	"github.com/openfmr/openfmr/internal/store"
)

func runMigrate(ctx context.Context, _ []string, out io.Writer) error {
	ownerURL, err := config.Require(config.OwnerDatabaseURL)
	if err != nil {
		return err
	}
	if adminURL := os.Getenv(config.AdminDatabaseURL); adminURL != "" {
		appURL, err := config.Require(config.DatabaseURL)
		if err != nil {
			return err
		}
		if err := database.Setup(ctx, adminURL, ownerURL, appURL); err != nil {
			return err
		}
	}
	conn, err := database.ConnectOwner(ctx, ownerURL)
	if err != nil {
		return err
	}
	defer conn.Close(context.WithoutCancel(ctx))

	ran, err := database.Migrate(ctx, conn)
	for _, name := range ran {
		fmt.Fprintln(out, "applied", name)
	}
	if err != nil {
		return err
	}
	err = store.PrepareSearch(ctx, conn, os.Getenv(config.PublicURL), func(line string) { fmt.Fprintln(out, line) })
	if err == nil {
		fmt.Fprintln(out, "database is up to date")
	}
	return err
}
