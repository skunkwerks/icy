package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/matryer/is"
	"github.com/skunkwerks/icy/pkg/access"
)

func TestParseMultipleKeys(t *testing.T) {
	is := is.New(t)
	td := t.TempDir()
	is.NoErr(os.Setenv("ICY_INITIAL_ADMIN_KEYS", "testdata/k1.pub\nssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFxIobhwtfdwN7m1TFt9wx3PsfvcAkISGPxmbmbauST8 a@b"))
	is.NoErr(os.Setenv("ICY_DATA_PATH", td))
	t.Cleanup(func() {
		is.NoErr(os.Unsetenv("ICY_INITIAL_ADMIN_KEYS"))
		is.NoErr(os.Unsetenv("ICY_DATA_PATH"))
	})
	cfg := DefaultConfig()
	is.NoErr(cfg.ParseEnv())
	is.Equal(cfg.InitialAdminKeys, []string{
		"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAINMwLvyV3ouVrTysUYGoJdl5Vgn5BACKov+n9PlzfPwH",
		"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFxIobhwtfdwN7m1TFt9wx3PsfvcAkISGPxmbmbauST8",
	})
}

func TestMergeInitAdminKeys(t *testing.T) {
	is := is.New(t)
	is.NoErr(os.Setenv("ICY_INITIAL_ADMIN_KEYS", "testdata/k1.pub"))
	t.Cleanup(func() { is.NoErr(os.Unsetenv("ICY_INITIAL_ADMIN_KEYS")) })
	cfg := &Config{
		DataPath:         t.TempDir(),
		InitialAdminKeys: []string{"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFxIobhwtfdwN7m1TFt9wx3PsfvcAkISGPxmbmbauST8 a@b"},
	}
	is.NoErr(cfg.WriteConfig())
	is.NoErr(cfg.Parse())
	is.Equal(cfg.InitialAdminKeys, []string{
		"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAINMwLvyV3ouVrTysUYGoJdl5Vgn5BACKov+n9PlzfPwH",
		"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFxIobhwtfdwN7m1TFt9wx3PsfvcAkISGPxmbmbauST8",
	})
}

func TestValidateInitAdminKeys(t *testing.T) {
	is := is.New(t)
	cfg := &Config{
		DataPath: t.TempDir(),
		InitialAdminKeys: []string{
			"testdata/k1.pub",
			"abc",
			"",
		},
	}
	is.NoErr(cfg.WriteConfig())
	is.NoErr(cfg.Parse())
	is.Equal(cfg.InitialAdminKeys, []string{
		"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAINMwLvyV3ouVrTysUYGoJdl5Vgn5BACKov+n9PlzfPwH",
	})
}

func TestCustomConfigLocation(t *testing.T) {
	is := is.New(t)
	td := t.TempDir()
	t.Cleanup(func() {
		is.NoErr(os.Unsetenv("ICY_CONFIG_LOCATION"))
	})

	// Test that we get data from the custom file location, and not from the data dir.
	is.NoErr(os.Setenv("ICY_CONFIG_LOCATION", "testdata/config.yaml"))
	is.NoErr(os.Setenv("ICY_DATA_PATH", td))
	cfg := DefaultConfig()
	is.NoErr(cfg.Parse())
	is.Equal(cfg.Name, "Test server name")
	// If we unset the custom location, then use the default location.
	is.NoErr(os.Unsetenv("ICY_CONFIG_LOCATION"))
	cfg = DefaultConfig()
	is.Equal(cfg.Name, "Icy")
	// Test that if the custom config location doesn't exist, default to datapath config.
	is.NoErr(os.Setenv("ICY_CONFIG_LOCATION", "testdata/config_nonexistent.yaml"))
	cfg = DefaultConfig()
	is.Equal(cfg.Name, "Icy")
}

func TestDefaultRepoDisabledByDefault(t *testing.T) {
	is := is.New(t)
	is.Equal(DefaultConfig().DefaultRepo, "")
}

func TestParseDefaultRepo(t *testing.T) {
	is := is.New(t)
	is.NoErr(os.Setenv("ICY_DEFAULT_REPO", "gitops"))
	t.Cleanup(func() {
		is.NoErr(os.Unsetenv("ICY_DEFAULT_REPO"))
	})
	cfg := DefaultConfig()
	is.NoErr(cfg.ParseEnv())
	is.Equal(cfg.DefaultRepo, "gitops")
}

func TestParseDefaultRepoFromFile(t *testing.T) {
	is := is.New(t)
	cfg := &Config{DataPath: t.TempDir()}
	is.NoErr(parseFile(cfg, "testdata/config_default_repo.yaml"))
	is.Equal(cfg.DefaultRepo, "gitops")
}

func TestParseMultipleHeaders(t *testing.T) {
	is := is.New(t)
	is.NoErr(os.Setenv("ICY_HTTP_CORS_ALLOWED_HEADERS", "Accept,Accept-Language,User-Agent"))
	t.Cleanup(func() {
		is.NoErr(os.Unsetenv("ICY_HTTP_CORS_ALLOWED_HEADERS"))
	})
	cfg := DefaultConfig()
	is.NoErr(cfg.ParseEnv())
	is.Equal(cfg.HTTP.CORS.AllowedHeaders, []string{
		"Accept",
		"Accept-Language",
		"User-Agent",
	})
}

func TestParseMultipleOrigins(t *testing.T) {
	is := is.New(t)
	is.NoErr(os.Setenv("ICY_HTTP_CORS_ALLOWED_ORIGINS", "http://example.com,https://example.com"))
	t.Cleanup(func() {
		is.NoErr(os.Unsetenv("ICY_HTTP_CORS_ALLOWED_ORIGINS"))
	})
	cfg := DefaultConfig()
	is.NoErr(cfg.ParseEnv())
	is.Equal(cfg.HTTP.CORS.AllowedOrigins, []string{
		"http://localhost:23232",
		"http://example.com",
		"https://example.com",
	})
}

func TestParseMultipleMethods(t *testing.T) {
	is := is.New(t)
	is.NoErr(os.Setenv("ICY_HTTP_CORS_ALLOWED_METHODS", "GET,POST,PUT"))
	t.Cleanup(func() {
		is.NoErr(os.Unsetenv("ICY_HTTP_CORS_ALLOWED_METHODS"))
	})
	cfg := DefaultConfig()
	is.NoErr(cfg.ParseEnv())
	is.Equal(cfg.HTTP.CORS.AllowedMethods, []string{
		"GET",
		"POST",
		"PUT",
	})
}

func TestAnonAccessEnvUnsetByDefault(t *testing.T) {
	is := is.New(t)
	cfg := DefaultConfig()
	is.NoErr(cfg.ParseEnv())
	// nil is the "no override" sentinel.
	is.True(cfg.AnonAccess == nil)
}

func TestParseAnonAccessEnv(t *testing.T) {
	is := is.New(t)
	is.NoErr(os.Setenv("ICY_ANON_ACCESS", access.AdminAccess.String()))
	t.Cleanup(func() {
		is.NoErr(os.Unsetenv("ICY_ANON_ACCESS"))
	})
	cfg := DefaultConfig()
	is.NoErr(cfg.ParseEnv())
	is.True(cfg.AnonAccess != nil)
	is.Equal(*cfg.AnonAccess, access.AdminAccess)
}

// An invalid anon-access level is rejected at parse time by AccessLevel's
// TextUnmarshaler, so it never reaches Validate as a bad value.
func TestParseRejectsInvalidAnonAccess(t *testing.T) {
	is := is.New(t)
	is.NoErr(os.Setenv("ICY_ANON_ACCESS", "not-a-real-access-level"))
	t.Cleanup(func() {
		is.NoErr(os.Unsetenv("ICY_ANON_ACCESS"))
	})
	cfg := DefaultConfig()
	err := cfg.ParseEnv()
	is.True(err != nil)
}

func TestAllowKeylessEnvUnsetByDefault(t *testing.T) {
	is := is.New(t)
	cfg := DefaultConfig()
	is.NoErr(cfg.ParseEnv())
	// nil is the "no override" sentinel — distinct from an explicit false.
	is.True(cfg.AllowKeyless == nil)
}

func TestParseAllowKeylessEnvTrue(t *testing.T) {
	is := is.New(t)
	is.NoErr(os.Setenv("ICY_ALLOW_KEYLESS", "true"))
	t.Cleanup(func() {
		is.NoErr(os.Unsetenv("ICY_ALLOW_KEYLESS"))
	})
	cfg := DefaultConfig()
	is.NoErr(cfg.ParseEnv())
	is.True(cfg.AllowKeyless != nil)
	is.Equal(*cfg.AllowKeyless, true)
}

func TestParseAllowKeylessEnvFalse(t *testing.T) {
	is := is.New(t)
	is.NoErr(os.Setenv("ICY_ALLOW_KEYLESS", "false"))
	t.Cleanup(func() {
		is.NoErr(os.Unsetenv("ICY_ALLOW_KEYLESS"))
	})
	cfg := DefaultConfig()
	is.NoErr(cfg.ParseEnv())
	// Explicit false must survive as a real override, not collapse back to
	// "unset" — that's the whole reason this field is a *bool.
	is.True(cfg.AllowKeyless != nil)
	is.Equal(*cfg.AllowKeyless, false)
}

func TestValidateClientStrictHostKeyChecking(t *testing.T) {
	for _, tt := range []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"", StrictHostKeyCheckingAcceptNew, false},
		{"accept-new", StrictHostKeyCheckingAcceptNew, false},
		{"yes", StrictHostKeyCheckingYes, false},
		// "no" is exactly the setting being removed; "ask" cannot work
		// without a terminal.
		{"no", "", true},
		{"ask", "", true},
		{"off", "", true},
	} {
		cfg := DefaultConfig()
		cfg.DataPath = t.TempDir()
		cfg.SSH.ClientStrictHostKeyChecking = tt.in
		err := cfg.Validate()
		if tt.wantErr {
			if err == nil {
				t.Errorf("Validate() with %q: expected error", tt.in)
			}
			continue
		}
		if err != nil {
			t.Errorf("Validate() with %q: %v", tt.in, err)
		}
		if cfg.SSH.ClientStrictHostKeyChecking != tt.want {
			t.Errorf("Validate() with %q = %q, want %q", tt.in, cfg.SSH.ClientStrictHostKeyChecking, tt.want)
		}
	}
}

func TestValidateRejectsUnquotableDataPath(t *testing.T) {
	for _, dp := range []string{`/data/"quoted"`, "/data/line\nbreak", "/data/cr\r"} {
		cfg := DefaultConfig()
		cfg.DataPath = dp
		if err := cfg.Validate(); err == nil {
			t.Errorf("Validate() accepted data path %q", dp)
		}
	}

	cfg := DefaultConfig()
	cfg.DataPath = t.TempDir() + "/Application Support/icy serve"
	if err := cfg.Validate(); err != nil {
		t.Errorf("Validate() rejected a data path with spaces: %v", err)
	}
}

func TestValidateParsesAllowedHosts(t *testing.T) {
	cfg := DefaultConfig()
	cfg.DataPath = t.TempDir()
	if len(cfg.SSH.AllowedHosts()) != 0 {
		t.Fatal("allowlist populated before Validate")
	}

	cfg.SSH.ClientAllowedHosts = []string{"git.internal.example", "", "10.0.0.0/8:2222", " "}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := cfg.SSH.ClientAllowedHosts; len(got) != 2 {
		t.Errorf("blank entries kept: %q", got)
	}
	if got := cfg.SSH.AllowedHosts(); len(got) != 2 {
		t.Errorf("parsed %d entries, want 2", len(got))
	}
	if err := cfg.SSH.AllowedHosts().Match("git.internal.example", ""); err != nil {
		t.Errorf("parsed allowlist does not match its own entry: %v", err)
	}

	cfg.SSH.ClientAllowedHosts = []string{"10.0.0.0/99"}
	if err := cfg.Validate(); err == nil {
		t.Error("Validate() accepted an invalid network")
	}
}

func TestValidateParsesWebhookAllowedNetworks(t *testing.T) {
	cfg := DefaultConfig()
	cfg.DataPath = t.TempDir()
	if len(cfg.Webhook.Allowlist()) != 0 {
		t.Fatal("allowlist populated before Validate")
	}

	cfg.Webhook.AllowedNetworks = []string{"10.0.0.0/8", "", "192.168.1.20", " "}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := cfg.Webhook.AllowedNetworks; len(got) != 2 {
		t.Errorf("blank entries kept: %q", got)
	}
	if got := cfg.Webhook.Allowlist(); len(got) != 2 {
		t.Errorf("parsed %d entries, want 2", len(got))
	}

	for _, bad := range []string{"ci.internal.example", "10.0.0.0/99", "10.0.0.1:80"} {
		cfg.Webhook.AllowedNetworks = []string{bad}
		if err := cfg.Validate(); err == nil {
			t.Errorf("Validate() accepted %q", bad)
		}
	}

	cfg.Webhook.AllowedNetworks = nil
	cfg.Webhook.MaxAttempts = -1
	if err := cfg.Validate(); err == nil {
		t.Error("Validate() accepted a negative max_attempts")
	}
}

func TestParseWebhookEnv(t *testing.T) {
	t.Setenv("ICY_DATA_PATH", t.TempDir())
	t.Setenv("ICY_WEBHOOK_ALLOWED_NETWORKS", "10.0.0.0/8,fd00::/8")
	t.Setenv("ICY_WEBHOOK_MAX_ATTEMPTS", "3")
	t.Setenv("ICY_WEBHOOK_RETRY_BACKOFF", "30s")
	cfg := DefaultConfig()
	if err := cfg.ParseEnv(); err != nil {
		t.Fatal(err)
	}
	if got := len(cfg.Webhook.Allowlist()); got != 2 {
		t.Errorf("parsed %d networks, want 2", got)
	}
	if cfg.Webhook.MaxAttempts != 3 {
		t.Errorf("MaxAttempts = %d, want 3", cfg.Webhook.MaxAttempts)
	}
	if cfg.Webhook.RetryBackoff.String() != "30s" {
		t.Errorf("RetryBackoff = %s, want 30s", cfg.Webhook.RetryBackoff)
	}

	// The environment the server hands to hooks reads back the same.
	env := cfg.Environ()
	for _, want := range []string{
		"ICY_WEBHOOK_ALLOWED_NETWORKS=10.0.0.0/8,fd00::/8",
		"ICY_WEBHOOK_MAX_ATTEMPTS=3",
		"ICY_WEBHOOK_RETRY_BACKOFF=30s",
	} {
		if !slices.Contains(env, want) {
			t.Errorf("Environ() missing %q", want)
		}
	}
}

func TestWebhookConfigFileRoundTrip(t *testing.T) {
	cfg := DefaultConfig()
	cfg.DataPath = t.TempDir()
	cfg.Webhook.AllowedNetworks = []string{"10.0.0.0/8"}
	path := filepath.Join(cfg.DataPath, "config.yaml")
	if err := writeConfig(cfg, path); err != nil {
		t.Fatal(err)
	}

	got := DefaultConfig()
	got.DataPath = cfg.DataPath
	if err := parseFile(got, path); err != nil {
		t.Fatal(err)
	}
	if len(got.Webhook.Allowlist()) != 1 || got.Webhook.MaxAttempts != 5 || got.Webhook.RetryBackoff != cfg.Webhook.RetryBackoff {
		t.Errorf("round trip lost webhook config: %+v", got.Webhook)
	}
}

func TestReleasesDefaults(t *testing.T) {
	cfg := DefaultConfig()
	if !cfg.Releases.Enabled || cfg.Releases.MaxFileSize != 1073741824 {
		t.Errorf("default releases config = %+v", cfg.Releases)
	}
}

func TestParseReleasesEnv(t *testing.T) {
	t.Setenv("ICY_DATA_PATH", t.TempDir())
	t.Setenv("ICY_RELEASES_ENABLED", "false")
	t.Setenv("ICY_RELEASES_MAX_FILE_SIZE", "1000")
	cfg := DefaultConfig()
	if err := cfg.ParseEnv(); err != nil {
		t.Fatal(err)
	}
	if cfg.Releases.Enabled || cfg.Releases.MaxFileSize != 1000 {
		t.Errorf("releases config = %+v", cfg.Releases)
	}

	// The environment the server hands to hooks reads back the same.
	env := cfg.Environ()
	for _, want := range []string{"ICY_RELEASES_ENABLED=false", "ICY_RELEASES_MAX_FILE_SIZE=1000"} {
		if !slices.Contains(env, want) {
			t.Errorf("Environ() missing %q", want)
		}
	}
}

func TestParseReleasesFromFile(t *testing.T) {
	is := is.New(t)
	t.Setenv("ICY_CONFIG_LOCATION", "testdata/config_releases.yaml")
	t.Setenv("ICY_DATA_PATH", t.TempDir())
	cfg := DefaultConfig()
	is.NoErr(cfg.Parse())
	is.Equal(cfg.Releases.Enabled, false)
	is.Equal(cfg.Releases.MaxFileSize, int64(2048))
}

func TestValidateRejectsNegativeReleaseSize(t *testing.T) {
	cfg := DefaultConfig()
	cfg.DataPath = t.TempDir()
	cfg.Releases.MaxFileSize = -1
	if err := cfg.Validate(); err == nil {
		t.Error("Validate() accepted a negative releases.max_file_size")
	}
	cfg = DefaultConfig()
	cfg.DataPath = t.TempDir()
	cfg.Releases.MaxFileSize = 0
	if err := cfg.Validate(); err != nil {
		t.Errorf("Validate() refused max_file_size 0: %v", err)
	}
}

func TestReleasesConfigFileRoundTrip(t *testing.T) {
	cfg := DefaultConfig()
	cfg.DataPath = t.TempDir()
	cfg.Releases.Enabled = false
	cfg.Releases.MaxFileSize = 4096
	path := filepath.Join(cfg.DataPath, "config.yaml")
	if err := writeConfig(cfg, path); err != nil {
		t.Fatal(err)
	}

	got := DefaultConfig()
	got.DataPath = cfg.DataPath
	if err := parseFile(got, path); err != nil {
		t.Fatal(err)
	}
	if got.Releases != cfg.Releases {
		t.Errorf("round trip lost releases config: %+v", got.Releases)
	}
}

// testSecretsKey is 32 zero bytes in base64.
const testSecretsKey = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="

// TestSecretsKeyFromEnvOnly checks that the key that seals bearer tokens
// comes from the environment and goes nowhere else: not to the config file,
// and not into the environment that hooks get.
func TestSecretsKeyFromEnvOnly(t *testing.T) {
	dp := t.TempDir()
	t.Setenv("ICY_DATA_PATH", dp)
	t.Setenv("ICY_SECRETS_KEY", testSecretsKey)
	t.Setenv("ICY_SECRETS_KEY_OLD", " "+testSecretsKey+"\n")
	cfg := DefaultConfig()
	if err := cfg.ParseEnv(); err != nil {
		t.Fatal(err)
	}
	keys, err := cfg.Secrets()
	if err != nil {
		t.Fatal(err)
	}
	if !keys.HasCurrent() || len(keys.Old) != 32 {
		t.Errorf("keys = current %d bytes, old %d bytes", len(keys.Current), len(keys.Old))
	}

	for _, kv := range cfg.Environ() {
		if strings.Contains(kv, "SECRETS_KEY") || strings.Contains(kv, testSecretsKey) {
			t.Errorf("Environ() has the secrets key: %s", strings.SplitN(kv, "=", 2)[0])
		}
	}

	path := filepath.Join(dp, "config.yaml")
	if err := writeConfig(cfg, path); err != nil {
		t.Fatal(err)
	}
	written, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(written), testSecretsKey) || strings.Contains(strings.ToLower(string(written)), "secrets_key") {
		t.Error("the config file has the secrets key")
	}

	// A key in the config file is not read. The file is on disk.
	if err := os.WriteFile(path, []byte("name: x\nsecrets_key: "+testSecretsKey+"\nsecretskey: "+testSecretsKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fromFile := DefaultConfig()
	fromFile.DataPath = dp
	if err := parseFile(fromFile, path); err == nil {
		if keys, _ := fromFile.Secrets(); keys.HasCurrent() {
			t.Error("the secrets key was read from the config file")
		}
	}
}

// TestSecretsKeyUnsetOrBad checks that no key is fine, and that a malformed
// one stops the config from loading without repeating its value.
func TestSecretsKeyUnsetOrBad(t *testing.T) {
	t.Setenv("ICY_DATA_PATH", t.TempDir())
	cfg := DefaultConfig()
	if err := cfg.ParseEnv(); err != nil {
		t.Fatal(err)
	}
	keys, err := cfg.Secrets()
	if err != nil || keys.HasCurrent() {
		t.Errorf("no key set: Secrets() = current %v, %v", keys.HasCurrent(), err)
	}

	for _, name := range []string{"ICY_SECRETS_KEY", "ICY_SECRETS_KEY_OLD"} {
		t.Run(name, func(t *testing.T) {
			const bad = "c2hvcnQta2V5LXZhbHVl"
			t.Setenv(name, bad)
			err := DefaultConfig().ParseEnv()
			if err == nil {
				t.Fatal("a malformed key was accepted")
			}
			if !strings.Contains(err.Error(), name) {
				t.Errorf("error does not say which variable: %v", err)
			}
			if strings.Contains(err.Error(), bad) {
				t.Errorf("error repeats the key: %v", err)
			}
		})
	}
}
