package admin

import (
	"fmt"

	"github.com/skunkwerks/icy/cmd"
	"github.com/skunkwerks/icy/pkg/backend"
	"github.com/skunkwerks/icy/pkg/config"
	"github.com/skunkwerks/icy/pkg/db"
	"github.com/skunkwerks/icy/pkg/db/migrate"
	"github.com/skunkwerks/icy/pkg/secrets"
	"github.com/spf13/cobra"
)

var (
	// Command is the admin command.
	Command = &cobra.Command{
		Use:   "admin",
		Short: "Administrate the server",
	}

	migrateCmd = &cobra.Command{
		Use:                "migrate",
		Short:              "Migrate the database to the latest version",
		PersistentPreRunE:  cmd.InitBackendContext,
		PersistentPostRunE: cmd.CloseDBContext,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			db := db.FromContext(ctx)
			if err := migrate.Migrate(ctx, db); err != nil {
				return fmt.Errorf("migration: %w", err)
			}

			return nil
		},
	}

	rollbackCmd = &cobra.Command{
		Use:                "rollback",
		Short:              "Rollback the database to the previous version",
		PersistentPreRunE:  cmd.InitBackendContext,
		PersistentPostRunE: cmd.CloseDBContext,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			db := db.FromContext(ctx)
			if err := migrate.Rollback(ctx, db); err != nil {
				return fmt.Errorf("rollback: %w", err)
			}

			return nil
		},
	}

	syncHooksCmd = &cobra.Command{
		Use:                "sync-hooks",
		Short:              "Update repository hooks",
		PersistentPreRunE:  cmd.InitBackendContext,
		PersistentPostRunE: cmd.CloseDBContext,
		RunE: func(c *cobra.Command, _ []string) error {
			ctx := c.Context()
			cfg := config.FromContext(ctx)
			be := backend.FromContext(ctx)
			if err := cmd.InitializeHooks(ctx, cfg, be); err != nil {
				return fmt.Errorf("initialize hooks: %w", err)
			}

			return nil
		},
	}

	rotateSecretsKeyCmd = &cobra.Command{
		Use:   "rotate-secrets-key",
		Short: "Seal webhook URLs, tokens and signing secrets with the current secrets key",
		Long: `Seal webhook URLs, bearer tokens and signing secrets with the current secrets key.

The keys come from the environment and are never written to disk:

  ICY_SECRETS_KEY      the current key, which seals new values
  ICY_SECRETS_KEY_OLD  the key it replaces, which only opens values

To change the key:

  1. Make a new key with "icy admin generate-secrets-key".
  2. Restart the server with the new key in ICY_SECRETS_KEY and the key
     it replaces in ICY_SECRETS_KEY_OLD.
  3. Run this command with the same two variables set.
  4. Restart the server without ICY_SECRETS_KEY_OLD.

A value that neither key opens stops the command, and nothing is changed.`,
		Args:               cobra.NoArgs,
		PersistentPreRunE:  cmd.InitBackendContext,
		PersistentPostRunE: cmd.CloseDBContext,
		RunE: func(c *cobra.Command, _ []string) error {
			ctx := c.Context()
			be := backend.FromContext(ctx)
			n, err := be.RotateSecretsKey(ctx)
			if err != nil {
				return fmt.Errorf("rotate secrets key: %w", err)
			}
			c.Printf("Sealed %d webhook values with the current key.\n", n)
			return nil
		},
	}

	generateSecretsKeyCmd = &cobra.Command{
		Use:   "generate-secrets-key",
		Short: "Print a new secrets key",
		Long: `Print a new random secrets key, for the ICY_SECRETS_KEY environment variable.

The key seals webhook URLs, bearer tokens and signing secrets. The server
does not start without it. Icy never stores it. Keep it in the
place where you keep the other secrets of the server, and give it to the
server through its environment.`,
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			key, err := secrets.NewKey()
			if err != nil {
				return err //nolint:wrapcheck
			}
			// To stdout, so that it can go straight into a secret store.
			_, err = fmt.Fprintln(c.OutOrStdout(), secrets.EncodeKey(key))
			return err //nolint:wrapcheck
		},
	}
)

func init() {
	Command.AddCommand(
		exportStateCmd(),
		checkStateCmd(),
		syncHooksCmd,
		rotateSecretsKeyCmd,
		generateSecretsKeyCmd,
		migrateCmd,
		rollbackCmd,
	)
}
