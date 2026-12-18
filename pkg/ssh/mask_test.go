package ssh

import (
	"slices"
	"strings"
	"testing"

	"github.com/skunkwerks/icy/pkg/config"
)

// TestMaskedCommand checks what the server logs of an ssh command line: the
// names of the command and of its flags, and no argument or flag value.
func TestMaskedCommand(t *testing.T) {
	cfg := config.DefaultConfig()
	secrets := []string{"s3cret", "hunter2", "icy", "org/app", "ci.example.com", "v1.0", "f.txt", "bob"}

	for _, tc := range []struct {
		in   string
		want string
	}{
		{
			"repo webhook create icy https://ci:hunter2@ci.example.com/hook -e push --secret s3cret",
			"repo webhook create *** *** -e *** --secret ***",
		},
		{
			"repo webhook update icy 1 --secret=s3cret -ss3cret --active=false",
			"repo webhook update *** *** --secret=*** -s*** --active=***",
		},
		// git over ssh
		{"git-upload-pack org/app", "git-upload-pack ***"},
		{"git-receive-pack 'org/app'", "git-receive-pack ***"},
		// An alias is logged under the name of its command.
		{"repo releases rm org/app v1.0 f.txt", "repo release delete *** *** ***"},
		{"repo collab add icy bob admin-access", "repo collab add *** *** ***"},
		// Words that are not a command or a flag of it are masked too.
		{"s3cret hunter2", "*** ***"},
		{"repo list --s3cret", "repo list ***"},
		{"repo list -9", "repo list ***"},
		{"repo --help", "repo --help"},
		{"repo webhook create -h", "repo webhook create -h"},
		// After "--" everything is an argument.
		{"repo create icy -- --secret s3cret", "repo create *** -- *** ***"},
		{"", ""},
	} {
		got := strings.Join(maskedCommand(rootCommand(cfg), strings.Fields(tc.in)), " ")
		if got != tc.want {
			t.Errorf("maskedCommand(%q)\n got  %q\n want %q", tc.in, got, tc.want)
		}
		for _, word := range strings.Fields(got) {
			if slices.ContainsFunc(secrets, func(s string) bool { return strings.Contains(word, s) }) {
				t.Errorf("maskedCommand(%q) = %q, which shows a value", tc.in, got)
			}
		}
	}
}
