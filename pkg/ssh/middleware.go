package ssh

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"charm.land/log/v2"
	"charm.land/ssh"
	"charm.land/wish/v2"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/skunkwerks/icy/pkg/backend"
	"github.com/skunkwerks/icy/pkg/config"
	"github.com/skunkwerks/icy/pkg/db"
	"github.com/skunkwerks/icy/pkg/proto"
	"github.com/skunkwerks/icy/pkg/ssh/cmd"
	"github.com/skunkwerks/icy/pkg/sshutils"
	"github.com/skunkwerks/icy/pkg/store"
	"github.com/spf13/cobra"
	gossh "golang.org/x/crypto/ssh"
)

// ErrPermissionDenied is returned when a user is not allowed connect.
var ErrPermissionDenied = fmt.Errorf("permission denied")

// AuthenticationMiddleware handles authentication.
func AuthenticationMiddleware(sh ssh.Handler) ssh.Handler {
	return func(s ssh.Session) {
		// XXX: The authentication key is set in the context but gossh doesn't
		// validate the authentication. We need to verify that the _last_ key
		// that was approved is the one that's being used.

		ctx := s.Context()
		be := backend.FromContext(ctx)

		var pkFp string
		perms := s.Permissions().Permissions
		pk := s.PublicKey()
		if pk != nil {
			// There is no public key stored in the context, public-key auth
			// was never requested, skip
			if perms == nil {
				wish.Fatalln(s, ErrPermissionDenied)
				return
			}

			pkFp = gossh.FingerprintSHA256(pk)
		}

		// Check if the key is the same as the one we have in context
		fp := perms.Extensions["pubkey-fp"]
		if fp != "" && fp != pkFp {
			wish.Fatalln(s, ErrPermissionDenied)
			return
		}

		ac := be.AllowKeyless(ctx)
		publicKeyCounter.WithLabelValues(strconv.FormatBool(ac || pk != nil)).Inc()
		if !ac && pk == nil {
			wish.Fatalln(s, ErrPermissionDenied)
			return
		}

		// Set the auth'd user, or anon, in the context
		var user proto.User
		if pk != nil {
			user, _ = be.UserByPublicKey(ctx, pk)
		}
		ctx.SetValue(proto.ContextKeyUser, user)

		sh(s)
	}
}

// ContextMiddleware adds the config, backend, and logger to the session context.
func ContextMiddleware(cfg *config.Config, dbx *db.DB, datastore store.Store, be *backend.Backend, logger *log.Logger) func(ssh.Handler) ssh.Handler {
	return func(sh ssh.Handler) ssh.Handler {
		return func(s ssh.Session) {
			ctx := s.Context()
			ctx.SetValue(sshutils.ContextKeySession, s)
			ctx.SetValue(config.ContextKey, cfg)
			ctx.SetValue(db.ContextKey, dbx)
			ctx.SetValue(store.ContextKey, datastore)
			ctx.SetValue(backend.ContextKey, be)
			ctx.SetValue(log.ContextKey, logger.WithPrefix("ssh"))
			sh(s)
		}
	}
}

var cliCommandCounter = promauto.NewCounterVec(prometheus.CounterOpts{
	Namespace: "icy",
	Subsystem: "cli",
	Name:      "commands_total",
	Help:      "Total times each command was called",
}, []string{"command"})

// CommandMiddleware handles git commands and CLI commands.
// This middleware must be run after the ContextMiddleware.
func CommandMiddleware(sh ssh.Handler) ssh.Handler {
	return func(s ssh.Session) {
		_, _, ptyReq := s.Pty()
		if ptyReq {
			sh(s)
			return
		}

		ctx := s.Context()
		cfg := config.FromContext(ctx)

		args := s.Command()
		cliCommandCounter.WithLabelValues(cmd.CommandName(args)).Inc()
		rootCmd := rootCommand(cfg)

		rootCmd.SetArgs(args)
		if len(args) == 0 {
			// otherwise it'll default to os.Args, which is not what we want.
			rootCmd.SetArgs([]string{"--help"})
		}
		rootCmd.SetIn(s)
		rootCmd.SetOut(s)
		rootCmd.SetErr(s.Stderr())
		rootCmd.SetContext(ctx)

		if err := rootCmd.ExecuteContext(ctx); err != nil {
			s.Exit(1) //nolint: errcheck
			return
		}
	}
}

// rootCommand builds the tree of ssh commands that a server with this
// config offers.
func rootCommand(cfg *config.Config) *cobra.Command {
	rootCmd := &cobra.Command{
		Short:        "Icy is a self-hostable Git server for the command line.",
		SilenceUsage: true,
	}
	rootCmd.CompletionOptions.DisableDefaultCmd = true

	rootCmd.SetUsageTemplate(cmd.UsageTemplate)
	rootCmd.SetUsageFunc(cmd.UsageFunc)
	rootCmd.AddCommand(
		cmd.GitUploadPackCommand(),
		cmd.GitUploadArchiveCommand(),
		cmd.GitReceivePackCommand(),
		cmd.RepoCommand(),
		cmd.SettingsCommand(),
		cmd.UserCommand(),
		cmd.InfoCommand(),
		cmd.PubkeyCommand(),
		cmd.SetUsernameCommand(),
		cmd.JWTCommand(),
		cmd.TokenCommand(),
	)

	if cfg.Web.Enabled && cfg.HTTP.Enabled {
		rootCmd.AddCommand(cmd.WebCommand())
	}

	if cfg.LFS.Enabled {
		rootCmd.AddCommand(
			cmd.GitLFSAuthenticateCommand(),
		)

		if cfg.LFS.SSHEnabled {
			rootCmd.AddCommand(
				cmd.GitLFSTransfer(),
			)
		}
	}
	return rootCmd
}

// argMask stands in for an argument or a flag value in the log.
const argMask = "***"

// maskedCommand returns an ssh command line as the log shows it: the name
// of the command and the names of its flags, with every argument and every
// flag value replaced. A command line can hold a secret, such as the
// --secret of a webhook or a password in a URL, and whoever ran it knows
// what they passed.
//
// A word is only kept when the command tree knows it: the names of the
// command and of its subcommands, and the flags that the command has.
// Anything else is masked, a mistyped command or flag included.
func maskedCommand(root *cobra.Command, args []string) []string {
	if len(args) == 0 {
		return nil
	}
	mask := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = argMask
		}
		return out
	}

	found, rest, err := root.Find(args)
	if err != nil || found == nil || found == root {
		return mask(len(args))
	}

	// The names from the root down, for an alias too.
	var out []string
	for c := found; c != nil && c != root; c = c.Parent() {
		out = append([]string{c.Name()}, out...)
	}

	hasFlag := func(name string) bool {
		return name == "help" || found.Flag(name) != nil
	}
	hasShort := func(letter string) bool {
		return letter == "h" || found.Flags().ShorthandLookup(letter) != nil ||
			found.InheritedFlags().ShorthandLookup(letter) != nil
	}
	for i, word := range rest {
		switch {
		case word == "--":
			// Everything after it is an argument.
			out = append(out, "--")
			return append(out, mask(len(rest)-i-1)...)
		case strings.HasPrefix(word, "--"):
			name, _, hasValue := strings.Cut(word[2:], "=")
			switch {
			case !hasFlag(name):
				out = append(out, argMask)
			case hasValue:
				out = append(out, "--"+name+"="+argMask)
			default:
				out = append(out, "--"+name)
			}
		case len(word) >= 2 && word[0] == '-' && hasShort(word[1:2]):
			// A value may follow the letter with no space, as in -sVALUE.
			if len(word) > 2 {
				out = append(out, word[:2]+argMask)
			} else {
				out = append(out, word)
			}
		default:
			out = append(out, argMask)
		}
	}
	return out
}

// LoggingMiddleware logs the ssh connection and the command that was run,
// with its arguments masked.
func LoggingMiddleware(sh ssh.Handler) ssh.Handler {
	return func(s ssh.Session) {
		ctx := s.Context()
		logger := log.FromContext(ctx).WithPrefix("ssh")
		ct := time.Now()
		hpk := sshutils.MarshalAuthorizedKey(s.PublicKey())
		ptyReq, _, isPty := s.Pty()
		addr := s.RemoteAddr().String()
		user := proto.UserFromContext(ctx)
		logArgs := []interface{}{
			"addr",
			addr,
			"cmd",
			maskedCommand(rootCommand(config.FromContext(ctx)), s.Command()),
		}

		if user != nil {
			logArgs = append([]interface{}{
				"username",
				user.Username(),
			}, logArgs...)
		}

		if isPty {
			logArgs = []interface{}{
				"term", ptyReq.Term,
				"width", ptyReq.Window.Width,
				"height", ptyReq.Window.Height,
			}
		}

		if config.IsVerbose() {
			logArgs = append(logArgs,
				"key", hpk,
				"envs", s.Environ(),
			)
		}

		msg := fmt.Sprintf("user %q", s.User())
		logger.Debug(msg+" connected", logArgs...)
		sh(s)
		logger.Debug(msg+" disconnected", append(logArgs, "duration", time.Since(ct))...)
	}
}
