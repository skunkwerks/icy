package testscript

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/charmbracelet/keygen"
	"github.com/rogpeppe/go-internal/testscript"
	"github.com/skunkwerks/icy/pkg/config"
	"github.com/skunkwerks/icy/pkg/db"
	"github.com/skunkwerks/icy/pkg/test"
	"github.com/spf13/cobra"
	"golang.org/x/crypto/ssh"
)

var (
	update  = flag.Bool("update", false, "update script files")
	binPath string
)

func PrepareBuildCommand(binPath string) *exec.Cmd {
	_, disableRaceSet := os.LookupEnv("ICY_DISABLE_RACE_CHECKS")
	if disableRaceSet {
		// don't add the -race flag
		return exec.Command("go", "build", "-cover", "-o", binPath, filepath.Join("..", "cmd", "icy")) //nolint:noctx
	}
	return exec.Command("go", "build", "-race", "-cover", "-o", binPath, filepath.Join("..", "cmd", "icy")) //nolint:noctx
}

func TestMain(m *testing.M) {
	tmp, err := os.MkdirTemp("", "icy*")
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to create temporary directory: %s", err)
		os.Exit(1)
	}
	defer os.RemoveAll(tmp)

	binPath = filepath.Join(tmp, "icy")
	if runtime.GOOS == "windows" {
		binPath += ".exe"
	}

	// Build the icy binary with -cover flag.
	cmd := PrepareBuildCommand(binPath)
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "failed to build icy binary: %s", err)
		os.Exit(1)
	}

	// Run tests
	os.Exit(m.Run())
}

func TestScript(t *testing.T) {
	flag.Parse()

	mkkey := func(name string) (string, *keygen.SSHKeyPair) {
		path := filepath.Join(t.TempDir(), name)
		pair, err := keygen.New(path, keygen.WithKeyType(keygen.Ed25519), keygen.WithWrite())
		if err != nil {
			t.Fatal(err)
		}
		return path, pair
	}

	admin1Key, admin1 := mkkey("admin1")
	_, admin2 := mkkey("admin2")
	user1Key, user1 := mkkey("user1")
	attackerKey, attacker := mkkey("attacker")
	attackerSigner := &maliciousSigner{
		publicKey: admin1.PublicKey(),
	}

	testscript.Run(t, testscript.Params{
		Dir:                 "./testdata/",
		UpdateScripts:       *update,
		RequireExplicitExec: true,
		Cmds: map[string]func(ts *testscript.TestScript, neg bool, args []string){
			"icy":                    cmdIcy("admin", admin1.Signer()),
			"uicy":                   cmdIcy("user1", user1.Signer()),
			"attackicy":              cmdIcy("attacker", attackerSigner, attacker.Signer()),
			"kicy":                   cmdKeylessIcy,
			"git":                    cmdGit(admin1Key),
			"ugit":                   cmdGit(user1Key),
			"agit":                   cmdGit(attackerKey),
			"curl":                   cmdCurl,
			"mkfile":                 cmdMkfile,
			"envfile":                cmdEnvfile,
			"envsubst":               cmdEnvsubst,
			"envmatch":               cmdEnvmatch,
			"readfile":               cmdReadfile,
			"dos2unix":               cmdDos2Unix,
			"new-webhook":            cmdNewWebhook,
			"new-local-webhook":      cmdNewLocalWebhook,
			"waitdelivery":           cmdWaitDelivery(admin1.Signer()),
			"ensureserverrunning":    cmdEnsureServerRunning,
			"ensureservernotrunning": cmdEnsureServerNotRunning,
			"stopserver":             cmdStopserver,
			"reloadserver":           cmdReloadserver,
			"ui":                     cmdUI(admin1.Signer()),
			"uui":                    cmdUI(user1.Signer()),
			"aui":                    cmdUI(attacker.Signer()),
		},
		Setup: func(e *testscript.Env) error {
			// Add binPath to PATH
			e.Setenv("PATH", fmt.Sprintf("%s%c%s", filepath.Dir(binPath), os.PathListSeparator, e.Getenv("PATH")))

			data := t.TempDir()
			sshPort := test.RandomPort()
			sshListen := fmt.Sprintf("localhost:%d", sshPort)
			gitPort := test.RandomPort()
			gitListen := fmt.Sprintf("localhost:%d", gitPort)
			httpPort := test.RandomPort()
			httpListen := fmt.Sprintf("localhost:%d", httpPort)
			statsPort := test.RandomPort()
			statsListen := fmt.Sprintf("localhost:%d", statsPort)
			serverName := "Test Icy"

			e.Setenv("DATA_PATH", data)
			e.Setenv("SSH_PORT", fmt.Sprintf("%d", sshPort))
			e.Setenv("HTTP_PORT", fmt.Sprintf("%d", httpPort))
			e.Setenv("STATS_PORT", fmt.Sprintf("%d", statsPort))
			e.Setenv("GIT_PORT", fmt.Sprintf("%d", gitPort))
			e.Setenv("ADMIN1_AUTHORIZED_KEY", admin1.AuthorizedKey())
			e.Setenv("ADMIN2_AUTHORIZED_KEY", admin2.AuthorizedKey())
			e.Setenv("USER1_AUTHORIZED_KEY", user1.AuthorizedKey())
			e.Setenv("ATTACKER_AUTHORIZED_KEY", attacker.AuthorizedKey())
			e.Setenv("SSH_KNOWN_HOSTS_FILE", filepath.Join(t.TempDir(), "known_hosts"))
			e.Setenv("SSH_KNOWN_CONFIG_FILE", filepath.Join(t.TempDir(), "config"))

			// This is used to set up test specific configuration and http endpoints
			e.Setenv("ICY_TESTRUN", "1")

			// This will disable the default lipgloss renderer colors
			e.Setenv("ICY_NO_COLOR", "1")

			// Icy debug environment variables
			for _, env := range []string{
				"ICY_DEBUG",
				"ICY_VERBOSE",
			} {
				if v, ok := os.LookupEnv(env); ok {
					e.Setenv(env, v)
				}
			}

			// TODO: test different configs
			cfg := config.DefaultConfig()
			cfg.DataPath = data
			cfg.Name = serverName
			cfg.InitialAdminKeys = []string{admin1.AuthorizedKey()}
			cfg.SSH.ListenAddr = sshListen
			cfg.SSH.PublicURL = "ssh://" + sshListen
			cfg.Git.ListenAddr = gitListen
			cfg.HTTP.ListenAddr = httpListen
			cfg.HTTP.PublicURL = "http://" + httpListen
			cfg.Stats.ListenAddr = statsListen
			cfg.LFS.Enabled = true

			// Parse os ICY environment variables
			if err := cfg.ParseEnv(); err != nil {
				return err
			}

			// Override the database data source if we're using postgres
			// so we can create a temporary database for the tests.
			if cfg.DB.Driver == "postgres" {
				cleanup, err := setupPostgres(e.T(), cfg)
				if err != nil {
					return err
				}
				if cleanup != nil {
					e.Defer(cleanup)
				}
			}

			for _, env := range cfg.Environ() {
				parts := strings.SplitN(env, "=", 2)
				if len(parts) != 2 {
					e.T().Fatal("invalid environment variable", env)
				}
				e.Setenv(parts[0], parts[1])
			}

			return nil
		},
	})
}

func cmdIcy(user string, keys ...ssh.Signer) func(ts *testscript.TestScript, neg bool, args []string) {
	return func(ts *testscript.TestScript, neg bool, args []string) {
		cli, err := ssh.Dial(
			"tcp",
			net.JoinHostPort("localhost", ts.Getenv("SSH_PORT")),
			&ssh.ClientConfig{
				User:            user,
				Auth:            []ssh.AuthMethod{ssh.PublicKeys(keys...)},
				HostKeyCallback: ssh.InsecureIgnoreHostKey(),
			},
		)
		ts.Check(err)
		defer cli.Close()

		sess, err := cli.NewSession()
		ts.Check(err)
		defer sess.Close()

		sess.Stdout = ts.Stdout()
		sess.Stderr = ts.Stderr()

		// "-stdin FILE" first sends the file as the command's stdin.
		if len(args) >= 2 && args[0] == "-stdin" {
			sess.Stdin = strings.NewReader(ts.ReadFile(args[1]))
			args = args[2:]
		}

		check(ts, sess.Run(strings.Join(args, " ")), neg)
	}
}

// cmdKeylessIcy is like cmdIcy, but authenticates with zero public keys,
// forcing keyboard-interactive auth -- the actual "no key offered at all"
// path that allow-keyless gates. This is distinct from cmdIcy/cmdUicy
// style helpers, which always offer a real key (registered or not) and so
// only ever exercise the anon-access path, not allow-keyless.
//
// A real ssh(1) binary can't reliably be used for this in a non-interactive
// test harness: OpenSSH's client refuses to send a keyboard-interactive
// request at all when stdin isn't a tty ("we did not send a packet, disable
// method"), regardless of BatchMode. golang.org/x/crypto/ssh has no such
// restriction, so it's used directly here instead of shelling out.
func cmdKeylessIcy(ts *testscript.TestScript, neg bool, args []string) {
	cli, err := ssh.Dial(
		"tcp",
		net.JoinHostPort("localhost", ts.Getenv("SSH_PORT")),
		&ssh.ClientConfig{
			User: "keyless",
			Auth: []ssh.AuthMethod{
				ssh.KeyboardInteractive(func(_, _ string, _ []string, _ []bool) ([]string, error) {
					return nil, nil
				}),
			},
			HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		},
	)
	ts.Check(err)
	defer cli.Close()

	sess, err := cli.NewSession()
	ts.Check(err)
	defer sess.Close()

	sess.Stdout = ts.Stdout()
	sess.Stderr = ts.Stderr()

	check(ts, sess.Run(strings.Join(args, " ")), neg)
}

func cmdUI(key ssh.Signer) func(ts *testscript.TestScript, neg bool, args []string) {
	return func(ts *testscript.TestScript, neg bool, args []string) {
		if len(args) < 1 {
			ts.Fatalf("usage: ui <quoted string input> [repository]")
			return
		}

		cli, err := ssh.Dial(
			"tcp",
			net.JoinHostPort("localhost", ts.Getenv("SSH_PORT")),
			&ssh.ClientConfig{
				User:            "git",
				Auth:            []ssh.AuthMethod{ssh.PublicKeys(key)},
				HostKeyCallback: ssh.InsecureIgnoreHostKey(),
			},
		)
		check(ts, err, neg)
		defer cli.Close()

		sess, err := cli.NewSession()
		check(ts, err, neg)
		defer sess.Close()

		// XXX: this is a hack to make the UI tests work
		// cmp command always complains about an extra newline
		// in the output
		defer ts.Stdout().Write([]byte("\n"))

		sess.Stdout = ts.Stdout()
		sess.Stderr = ts.Stderr()

		stdin, err := sess.StdinPipe()
		check(ts, err, neg)

		err = sess.RequestPty("dumb", 40, 80, ssh.TerminalModes{})
		check(ts, err, neg)
		// An optional repository name opens the TUI on that repository.
		initialRepo := ""
		if len(args) > 1 {
			initialRepo = args[1]
		}
		check(ts, sess.Start(initialRepo), neg)

		in, err := strconv.Unquote(args[0])
		check(ts, err, neg)
		reader := strings.NewReader(in)
		go func() {
			defer stdin.Close()
			for {
				r, _, err := reader.ReadRune()
				if err == io.EOF {
					break
				}
				check(ts, err, neg)
				_, _ = io.WriteString(stdin, string(r))

				// Wait for the UI to process the input
				time.Sleep(100 * time.Millisecond)
			}
		}()

		check(ts, sess.Wait(), neg)
	}
}

func cmdDos2Unix(ts *testscript.TestScript, neg bool, args []string) {
	if neg {
		ts.Fatalf("unsupported: ! dos2unix")
	}
	if len(args) < 1 {
		ts.Fatalf("usage: dos2unix paths...")
	}
	for _, arg := range args {
		filename := ts.MkAbs(arg)
		data, err := os.ReadFile(filename)
		if err != nil {
			ts.Fatalf("%s: %v", filename, err)
		}

		// Replace all '\r\n' with '\n'.
		data = bytes.ReplaceAll(data, []byte{'\r', '\n'}, []byte{'\n'})

		if err := os.WriteFile(filename, data, 0o644); err != nil {
			ts.Fatalf("%s: %v", filename, err)
		}
	}
}

var sshConfig = `
Host *
  UserKnownHostsFile %q
  StrictHostKeyChecking no
  IdentityAgent none
  IdentitiesOnly yes
  ServerAliveInterval 60
`

func cmdGit(key string) func(ts *testscript.TestScript, neg bool, args []string) {
	return func(ts *testscript.TestScript, neg bool, args []string) {
		ts.Check(os.WriteFile(
			ts.Getenv("SSH_KNOWN_CONFIG_FILE"),
			[]byte(fmt.Sprintf(sshConfig, ts.Getenv("SSH_KNOWN_HOSTS_FILE"))),
			0o600,
		))
		sshArgs := []string{
			"-F", filepath.ToSlash(ts.Getenv("SSH_KNOWN_CONFIG_FILE")),
			"-i", filepath.ToSlash(key),
		}
		ts.Setenv(
			"GIT_SSH_COMMAND",
			strings.Join(append([]string{"ssh"}, sshArgs...), " "),
		)
		// Disable git prompting for credentials.
		ts.Setenv("GIT_TERMINAL_PROMPT", "0")
		args = append([]string{
			"-c", "user.email=john@example.com",
			"-c", "user.name=John Doe",
		}, args...)
		check(ts, ts.Exec("git", args...), neg)
	}
}

func cmdMkfile(ts *testscript.TestScript, neg bool, args []string) {
	if len(args) < 2 {
		ts.Fatalf("usage: mkfile path content")
	}
	check(ts, os.WriteFile(
		ts.MkAbs(args[0]),
		[]byte(strings.Join(args[1:], " ")),
		0o644,
	), neg)
}

func check(ts *testscript.TestScript, err error, neg bool) {
	if neg && err == nil {
		ts.Fatalf("expected error, got nil")
	}
	if !neg {
		ts.Check(err)
	}
}

func cmdReadfile(ts *testscript.TestScript, neg bool, args []string) {
	ts.Stdout().Write([]byte(ts.ReadFile(args[0])))
}

func cmdEnvfile(ts *testscript.TestScript, neg bool, args []string) {
	if len(args) < 1 {
		ts.Fatalf("usage: envfile key=file...")
	}

	for _, arg := range args {
		parts := strings.SplitN(arg, "=", 2)
		if len(parts) != 2 {
			ts.Fatalf("usage: envfile key=file...")
		}
		key := parts[0]
		file := parts[1]
		ts.Setenv(key, strings.TrimSpace(ts.ReadFile(file)))
	}
}

// cmdEnvmatch sets key to the first group of the first match of a regular
// expression in a file.
func cmdEnvmatch(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 3 {
		ts.Fatalf("usage: envmatch key file regexp")
	}
	re, err := regexp.Compile(args[2])
	ts.Check(err)
	m := re.FindStringSubmatch(ts.ReadFile(args[1]))
	if len(m) < 2 {
		ts.Fatalf("envmatch: no match for %q in %s", args[2], args[1])
	}
	ts.Setenv(args[0], m[1])
}

// cmdEnvsubst copies src to dst, replacing $VAR and ${VAR} with the
// script's environment.
func cmdEnvsubst(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 2 {
		ts.Fatalf("usage: envsubst src dst")
	}
	out := os.Expand(ts.ReadFile(args[0]), ts.Getenv)
	ts.Check(os.WriteFile(ts.MkAbs(args[1]), []byte(out), 0o644))
}

func cmdNewWebhook(ts *testscript.TestScript, neg bool, args []string) {
	if len(args) != 1 {
		ts.Fatalf("usage: new-webhook <env-name>")
	}

	// webhook.site rate limits shared CI runners, so retry a few times and
	// wait out the limit between attempts.
	const (
		whSite   = "https://webhook.site"
		attempts = 5
		backoff  = 40 * time.Second
	)
	var lastErr error
	for i := range attempts {
		if i > 0 {
			ts.Logf("new-webhook: attempt %d failed: %v, retrying in %s", i, lastErr, backoff)
			time.Sleep(backoff)
		}
		uuid, err := newWebhookSiteToken(whSite)
		if err == nil {
			ts.Setenv(args[0], whSite+"/"+uuid)
			return
		}
		lastErr = err
	}
	check(ts, lastErr, neg)
}

// cmdNewLocalWebhook starts a webhook receiver on 127.0.0.1 for the length
// of the script and sets the named variable to its URL. It answers 200 and
// appends each request's X-Icy-Event and X-Icy-Delivery headers to the log
// file named by the second argument, and its Authorization header as
// auth=VALUE when there is one.
//
// The server refuses loopback unless webhook.allowed_networks lists it, so
// scripts using this set ICY_WEBHOOK_ALLOWED_NETWORKS before starting it.
func cmdNewLocalWebhook(ts *testscript.TestScript, neg bool, args []string) {
	if len(args) != 2 {
		ts.Fatalf("usage: new-local-webhook <env-name> <log-file>")
	}
	logPath := ts.MkAbs(args[1])
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body) //nolint:errcheck
		f, err := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err == nil {
			auth := ""
			if v := r.Header.Get("Authorization"); v != "" {
				auth = " auth=" + v
			}
			fmt.Fprintf(f, "%s %s%s\n", r.Header.Get("X-Icy-Event"), r.Header.Get("X-Icy-Delivery"), auth)
			f.Close() //nolint:errcheck
		}
		w.WriteHeader(http.StatusOK)
	}))
	ts.Defer(srv.Close)
	ts.Setenv(args[0], srv.URL+"/hook")
}

// cmdWaitDelivery runs "repo webhook deliveries list REPO ID" as an admin
// until a line of its output matches the pattern, or fails after 30
// seconds. Webhooks are sent by a worker in the server after the push has
// returned, so scripts wait for the delivery to show up.
func cmdWaitDelivery(key ssh.Signer) func(ts *testscript.TestScript, neg bool, args []string) {
	return func(ts *testscript.TestScript, neg bool, args []string) {
		if len(args) != 3 {
			ts.Fatalf("usage: waitdelivery <repo> <webhook-id> <pattern>")
		}
		re, err := regexp.Compile(args[2])
		ts.Check(err)

		// stdout and stderr are copied by separate goroutines, so they
		// need separate buffers. They are joined once Run has returned.
		var out, errOut bytes.Buffer
		deadline := time.Now().Add(30 * time.Second)
		for {
			out.Reset()
			errOut.Reset()
			cli, err := ssh.Dial(
				"tcp",
				net.JoinHostPort("localhost", ts.Getenv("SSH_PORT")),
				&ssh.ClientConfig{
					User:            "admin",
					Auth:            []ssh.AuthMethod{ssh.PublicKeys(key)},
					HostKeyCallback: ssh.InsecureIgnoreHostKey(),
				},
			)
			ts.Check(err)
			sess, err := cli.NewSession()
			ts.Check(err)
			sess.Stdout = &out
			sess.Stderr = &errOut
			runErr := sess.Run(fmt.Sprintf("repo webhook deliveries list %s %s", args[0], args[1]))
			out.Write(errOut.Bytes()) //nolint:errcheck
			sess.Close()              //nolint:errcheck
			cli.Close()               //nolint:errcheck

			if runErr == nil && re.Match(out.Bytes()) {
				ts.Stdout().Write(out.Bytes()) //nolint:errcheck
				return
			}
			if time.Now().After(deadline) {
				ts.Fatalf("no delivery matching %q after 30 seconds, last output:\n%s", args[2], out.String())
			}
			time.Sleep(250 * time.Millisecond)
		}
	}
}

// newWebhookSiteToken asks webhook.site for a new endpoint and returns its UUID.
func newWebhookSiteToken(site string) (string, error) {
	req, err := http.NewRequest(http.MethodPost, site+"/token", nil) //nolint:noctx
	if err != nil {
		return "", err //nolint:wrapcheck
	}
	req.Header.Set("Accept", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err //nolint:wrapcheck
	}
	defer resp.Body.Close() //nolint:errcheck

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return "", fmt.Errorf("webhook.site returned %s", resp.Status)
	}
	var token struct {
		UUID string `json:"uuid"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&token); err != nil {
		return "", fmt.Errorf("decode webhook.site token: %w", err)
	}
	if token.UUID == "" {
		return "", errors.New("webhook.site returned no uuid")
	}
	return token.UUID, nil
}

// curlJars holds the named cookie jars of curl --jar, per test script.
var curlJars sync.Map

// curlJar returns the cookie jar called name for ts, creating it on first
// use.
func curlJar(ts *testscript.TestScript, name string) http.CookieJar {
	type key struct {
		ts   *testscript.TestScript
		name string
	}
	jar, _ := cookiejar.New(nil)
	j, _ := curlJars.LoadOrStore(key{ts, name}, jar)
	return j.(http.CookieJar)
}

func cmdCurl(ts *testscript.TestScript, neg bool, args []string) {
	var verbose bool
	var headers []string
	var data string
	var jarName string
	var uploadFile string
	var status bool
	method := http.MethodGet

	cmd := &cobra.Command{
		Use:  "curl",
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			url, err := url.Parse(args[0])
			if err != nil {
				return err
			}

			// -T sends a file as the body, with PUT unless -X says
			// otherwise, as curl does.
			if uploadFile != "" {
				b, err := os.ReadFile(ts.MkAbs(uploadFile))
				if err != nil {
					return err
				}
				data = string(b)
				if !cmd.Flags().Changed("request") {
					method = http.MethodPut
				}
			}

			req, err := http.NewRequest(method, url.String(), nil) //nolint:noctx
			if err != nil {
				return err
			}

			if data != "" {
				req.Body = io.NopCloser(strings.NewReader(data))
				req.ContentLength = int64(len(data))
			}

			if verbose {
				fmt.Fprintf(cmd.ErrOrStderr(), "< %s %s\n", req.Method, url.String())
			}

			for _, header := range headers {
				parts := strings.SplitN(header, ":", 2)
				if len(parts) != 2 {
					return fmt.Errorf("invalid header: %s", header)
				}
				req.Header.Add(strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1]))
			}

			if userInfo := url.User; userInfo != nil {
				password, _ := userInfo.Password()
				req.SetBasicAuth(userInfo.Username(), password)
			}

			if verbose {
				for key, values := range req.Header {
					for _, value := range values {
						fmt.Fprintf(cmd.ErrOrStderr(), "< %s: %s\n", key, value)
					}
				}
			}

			client := http.DefaultClient
			if jarName != "" {
				client = &http.Client{Jar: curlJar(ts, jarName)}
			}

			resp, err := client.Do(req)
			if err != nil {
				return err
			}

			if verbose {
				fmt.Fprintf(ts.Stderr(), "> %s\n", resp.Status)
				for key, values := range resp.Header {
					for _, value := range values {
						fmt.Fprintf(cmd.ErrOrStderr(), "> %s: %s\n", key, value)
					}
				}
			}

			defer resp.Body.Close()
			buf, err := io.ReadAll(resp.Body)
			if err != nil {
				return err
			}

			if status {
				cmd.Printf("HTTP %d\n", resp.StatusCode)
			}
			cmd.Print(string(buf))

			return nil
		},
	}

	cmd.SetArgs(args)
	cmd.SetOut(ts.Stdout())
	cmd.SetErr(ts.Stderr())

	cmd.Flags().BoolVarP(&verbose, "verbose", "v", verbose, "verbose")
	cmd.Flags().StringArrayVarP(&headers, "header", "H", nil, "HTTP header")
	cmd.Flags().StringVarP(&method, "request", "X", method, "HTTP method")
	cmd.Flags().StringVarP(&data, "data", "d", data, "HTTP data")
	cmd.Flags().StringVar(&jarName, "jar", "", "keep cookies in the named jar across curl calls")
	cmd.Flags().StringVarP(&uploadFile, "upload-file", "T", "", "send this file as the body, with PUT by default")
	cmd.Flags().BoolVar(&status, "status", false, "print the HTTP status as a first line, HTTP <code>")

	check(ts, cmd.Execute(), neg)
}

func cmdEnsureServerRunning(ts *testscript.TestScript, neg bool, args []string) {
	if len(args) < 1 {
		ts.Fatalf("Must supply a TCP port of one of the services to connect to. " +
			"These are set as env vars as they are randomized. " +
			"Example usage: \"cmdensureserverrunning SSH_PORT\"\n" +
			"Valid values for the env var: SSH_PORT|HTTP_PORT|GIT_PORT|STATS_PORT")
	}

	port := ts.Getenv(args[0])

	// verify that the server is up
	addr := net.JoinHostPort("localhost", port)
	deadline := time.Now().Add(30 * time.Second)
	for {
		conn, _ := net.DialTimeout( //nolint:noctx
			"tcp",
			addr,
			time.Second,
		)
		if conn != nil {
			ts.Logf("Server is running on port: %s", port)
			conn.Close()
			break
		}
		if time.Now().After(deadline) {
			ts.Fatalf("server on port %s did not start within 30 seconds", port)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func cmdEnsureServerNotRunning(ts *testscript.TestScript, neg bool, args []string) {
	if len(args) < 1 {
		ts.Fatalf("Must supply a TCP port of one of the services to connect to. " +
			"These are set as env vars as they are randomized. " +
			"Example usage: \"cmdensureservernotrunning SSH_PORT\"\n" +
			"Valid values for the env var: SSH_PORT|HTTP_PORT|GIT_PORT|STATS_PORT")
	}

	port := ts.Getenv(args[0])

	// verify that the server is not up
	addr := net.JoinHostPort("localhost", port)
	conn, _ := net.DialTimeout( //nolint:noctx
		"tcp",
		addr,
		time.Second,
	)
	if conn != nil {
		ts.Fatalf("server is running on port %s while it should not be running", port)
		conn.Close()
	}
}

func cmdStopserver(ts *testscript.TestScript, neg bool, args []string) {
	// stop the server
	resp, err := http.DefaultClient.Head(fmt.Sprintf("%s/__stop", ts.Getenv("ICY_HTTP_PUBLIC_URL"))) //nolint:noctx
	check(ts, err, neg)
	resp.Body.Close()
	time.Sleep(time.Second * 2) // Allow some time for the server to stop
}

// cmdReloadserver asks the server to reload, as SIGHUP does, and waits for
// the reload to finish.
func cmdReloadserver(ts *testscript.TestScript, neg bool, args []string) {
	resp, err := http.DefaultClient.Head(fmt.Sprintf("%s/__reload", ts.Getenv("ICY_HTTP_PUBLIC_URL"))) //nolint:noctx
	check(ts, err, neg)
	if resp != nil {
		resp.Body.Close()
	}
}

func setupPostgres(t testscript.T, cfg *config.Config) (func(), error) {
	// Indicates postgres
	// Create a disposable database
	rnd := rand.New(rand.NewSource(time.Now().UnixNano()))
	dbName := fmt.Sprintf("icy_test_%d", rnd.Int63())
	dbDsn := cfg.DB.DataSource
	if dbDsn == "" {
		cfg.DB.DataSource = "postgres://postgres@localhost:5432/postgres?sslmode=disable"
	}

	dbUrl, err := url.Parse(cfg.DB.DataSource)
	if err != nil {
		return nil, err
	}

	scheme := dbUrl.Scheme
	if scheme == "" {
		scheme = "postgres"
	}

	host := dbUrl.Hostname()
	if host == "" {
		host = "localhost"
	}

	connInfo := fmt.Sprintf("host=%s sslmode=disable", host)
	username := dbUrl.User.Username()
	if username != "" {
		connInfo += fmt.Sprintf(" user=%s", username)
		password, ok := dbUrl.User.Password()
		if ok {
			username = fmt.Sprintf("%s:%s", username, password)
			connInfo += fmt.Sprintf(" password=%s", password)
		}
		username = fmt.Sprintf("%s@", username)
	} else {
		connInfo += " user=postgres"
		username = "postgres@"
	}

	port := dbUrl.Port()
	if port != "" {
		connInfo += fmt.Sprintf(" port=%s", port)
		port = fmt.Sprintf(":%s", port)
	}

	cfg.DB.DataSource = fmt.Sprintf("%s://%s%s%s/%s?sslmode=disable",
		scheme,
		username,
		host,
		port,
		dbName,
	)

	// Create the database
	dbx, err := db.Open(context.TODO(), cfg.DB.Driver, connInfo)
	if err != nil {
		return nil, err
	}

	if _, err := dbx.ExecContext(context.TODO(), "CREATE DATABASE "+dbName); err != nil {
		return nil, err
	}

	return func() {
		dbx, err := db.Open(context.TODO(), cfg.DB.Driver, connInfo)
		if err != nil {
			t.Fatal("failed to open database", dbName, err)
		}

		if _, err := dbx.ExecContext(context.TODO(), "DROP DATABASE "+dbName); err != nil {
			t.Fatal("failed to drop database", dbName, err)
		}
	}, nil
}

type maliciousSigner struct {
	publicKey ssh.PublicKey
}

var _ ssh.Signer = (*maliciousSigner)(nil)

// PublicKey implements ssh.Signer.
func (m *maliciousSigner) PublicKey() ssh.PublicKey {
	return m.publicKey
}

// Sign implements ssh.Signer.
func (m *maliciousSigner) Sign(rand io.Reader, data []byte) (*ssh.Signature, error) {
	// The attacker doesn't know how to sign the data without a private key.
	return &ssh.Signature{}, nil
}
