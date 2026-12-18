package serve

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"charm.land/log/v2"
	"github.com/skunkwerks/icy/cmd"
	"github.com/skunkwerks/icy/pkg/backend"
	"github.com/skunkwerks/icy/pkg/config"
	"github.com/skunkwerks/icy/pkg/db"
	"github.com/skunkwerks/icy/pkg/db/migrate"
	"github.com/skunkwerks/icy/pkg/secrets"
	"github.com/spf13/cobra"
)

var (
	syncHooks   bool
	stateSource string

	// Command is the serve command.
	Command = &cobra.Command{
		Use:                "serve",
		Short:              "Start the server",
		Args:               cobra.NoArgs,
		PersistentPreRunE:  cmd.InitBackendContext,
		PersistentPostRunE: cmd.CloseDBContext,
		RunE: func(c *cobra.Command, _ []string) error {
			ctx := c.Context()
			cfg := config.DefaultConfig()
			if cfg.Exist() {
				if err := cfg.ParseFile(); err != nil {
					return fmt.Errorf("parse config file: %w", err)
				}
			} else {
				if err := cfg.WriteConfig(); err != nil {
					return fmt.Errorf("write config file: %w", err)
				}
			}

			if err := cfg.ParseEnv(); err != nil {
				return fmt.Errorf("parse environment variables: %w", err)
			}

			// Create custom hooks directory if it doesn't exist
			customHooksPath := filepath.Join(cfg.DataPath, "hooks")
			if _, err := os.Stat(customHooksPath); err != nil && os.IsNotExist(err) {
				os.MkdirAll(customHooksPath, os.ModePerm) //nolint: errcheck
				// Generate update hook example without executable permissions
				hookPath := filepath.Join(customHooksPath, "update.sample")
				//nolint: gosec
				if err := os.WriteFile(hookPath, []byte(updateHookExample), 0o744); err != nil {
					return fmt.Errorf("failed to generate update hook example: %w", err)
				}
			}

			// Create log directory if it doesn't exist
			logPath := filepath.Join(cfg.DataPath, "log")
			if _, err := os.Stat(logPath); err != nil && os.IsNotExist(err) {
				os.MkdirAll(logPath, os.ModePerm) //nolint: errcheck
			}

			db := db.FromContext(ctx)
			if err := migrate.Migrate(ctx, db); err != nil {
				return fmt.Errorf("migration error: %w", err)
			}

			// The key that seals webhook bearer tokens came from the
			// environment and is in the config by now. Take it out of
			// the environment, so that the git processes and the hooks
			// that the server starts do not inherit it.
			dropSecretsFromEnv()
			// The server does not start without the key. It says why in
			// the log and in the error that it exits with.
			if err := backend.FromContext(ctx).CheckSecretsKey(ctx); err != nil {
				log.FromContext(ctx).Error("not starting", "err", err)
				return fmt.Errorf("secrets key: %w", err)
			}

			// A crash in the middle of a release upload leaves its temp
			// file behind. No upload is running yet, so remove them.
			if _, err := backend.FromContext(ctx).RemoveStaleReleaseUploads(); err != nil {
				return fmt.Errorf("release uploads: %w", err)
			}

			// The backend holds the config from the context, so the
			// flag has to land there.
			if err := config.FromContext(ctx).SetStateSource(stateSource); err != nil {
				return err
			}
			if err := applyConfigState(ctx); err != nil {
				return err
			}

			s, err := NewServer(ctx)
			if err != nil {
				return fmt.Errorf("start server: %w", err)
			}

			if syncHooks {
				be := backend.FromContext(ctx)
				if err := cmd.InitializeHooks(ctx, cfg, be); err != nil {
					return fmt.Errorf("initialize hooks: %w", err)
				}
			}

			lch := make(chan error, 1)
			done := make(chan os.Signal, 1)
			testStop := make(chan struct{})
			testReload := make(chan chan struct{})

			signal.Notify(done, os.Interrupt, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)

			// This endpoint is added for testing purposes
			// It allows us to stop the server from the test suite.
			// This is needed since Windows doesn't support signals.
			if testRun, _ := strconv.ParseBool(os.Getenv("ICY_TESTRUN")); testRun {
				h := s.HTTPServer.Server.Handler
				s.HTTPServer.Server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/__stop" && r.Method == http.MethodHead {
						close(testStop)
						return
					}
					// Stands in for SIGHUP, which Windows lacks, and
					// answers once the reload is done.
					if r.URL.Path == "/__reload" && r.Method == http.MethodHead {
						reloaded := make(chan struct{})
						testReload <- reloaded
						<-reloaded
						return
					}
					h.ServeHTTP(w, r)
				})
			}

			go func() {
				lch <- s.Start()
			}()

			for {
				select {
				case err := <-lch:
					if err != nil {
						return fmt.Errorf("server error: %w", err)
					}
					// Server exited cleanly; shut down
					goto shutdown
				case sig := <-done:
					if sig == syscall.SIGHUP {
						s.logger.Info("received SIGHUP signal, reloading TLS certificates if enabled")
						if err := s.ReloadCertificates(); err != nil {
							s.logger.Error("failed to reload TLS certificates", "err", err)
						}
						s.ReloadState()
						continue
					}
					// Real signal received; shut down
					goto shutdown
				case reloaded := <-testReload:
					s.ReloadState()
					close(reloaded)
				case <-testStop:
					// Test hook triggered; shut down
					goto shutdown
				}
			}

		shutdown:
			ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			if err := s.Shutdown(ctx); err != nil {
				return err
			}

			return nil
		},
	}
)

func init() {
	Command.Flags().BoolVarP(&syncHooks, "sync-hooks", "", false, "synchronize hooks for all repositories before running the server")
	Command.Flags().StringVar(&stateSource, "state-source", "", `where users, repositories and access come from, "db" or "config" (default from ICY_STATE_SOURCE or state_source in config.yaml, else "db")`)
}

const updateHookExample = `#!/bin/sh
#
# An example hook script to echo information about the push
# and send it to the client.
#
# To enable this hook, rename this file to "update" and make it executable.

refname="$1"
oldrev="$2"
newrev="$3"

# Safety check
if [ -z "$GIT_DIR" ]; then
        echo "Don't run this script from the command line." >&2
        echo " (if you want, you could supply GIT_DIR then run" >&2
        echo "  $0 <ref> <oldrev> <newrev>)" >&2
        exit 1
fi

if [ -z "$refname" -o -z "$oldrev" -o -z "$newrev" ]; then
        echo "usage: $0 <ref> <oldrev> <newrev>" >&2
        exit 1
fi

# Check types
# if $newrev is 0000...0000, it's a commit to delete a ref.
zero=$(git hash-object --stdin </dev/null | tr '[0-9a-f]' '0')
if [ "$newrev" = "$zero" ]; then
        newrev_type=delete
else
        newrev_type=$(git cat-file -t $newrev)
fi

echo "Hi from Icy update hook!"
echo
echo "Repository: $ICY_REPO_NAME"
echo "RefName: $refname"
echo "Change Type: $newrev_type"
echo "Old SHA1: $oldrev"
echo "New SHA1: $newrev"

exit 0
`

// dropSecretsFromEnv removes the secrets keys from the environment of this
// process. The config has them by the time it is called.
func dropSecretsFromEnv() {
	os.Unsetenv(secrets.EnvKey)    //nolint:errcheck
	os.Unsetenv(secrets.EnvOldKey) //nolint:errcheck
}
