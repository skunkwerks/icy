package webhook

import (
	"net/url"
	"strings"
	"testing"
	"time"
)

// TestFormBodyHoldsEveryField checks that a form body has the same fields
// as the JSON one. Nested values use brackets, and each commit of a push
// has its own index.
func TestFormBodyHoldsEveryField(t *testing.T) {
	when := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	push := testPushEvent(7, "refs/heads/main", testAfter,
		Commit{
			ID: "aaa", Title: "Fix the build", Message: "Fix the build\n\nIt was broken.",
			Author:    Author{Name: "Frankie", Email: "frankie@example.com", Date: when},
			Committer: Author{Name: "Sam", Email: "sam@example.com", Date: when},
			Timestamp: when,
		},
		Commit{ID: "bbb", Title: "Add a test", Message: "Add a test"},
	)
	push.Sender = User{ID: 2, Username: "frankie"}

	body, err := render(ContentTypeForm, push)
	if err != nil {
		t.Fatal(err)
	}
	got, err := url.ParseQuery(body)
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{
		"event":                       "push",
		"ref":                         "refs/heads/main",
		"repository[name]":            "repo",
		"repository[id]":              "7",
		"sender[username]":            "frankie",
		"commits[0][id]":              "aaa",
		"commits[0][title]":           "Fix the build",
		"commits[0][message]":         "Fix the build\n\nIt was broken.",
		"commits[0][author][name]":    "Frankie",
		"commits[0][author][email]":   "frankie@example.com",
		"commits[0][committer][name]": "Sam",
		"commits[1][id]":              "bbb",
		"commits[1][message]":         "Add a test",
	} {
		if vals := got[key]; len(vals) != 1 || vals[0] != want {
			t.Errorf("form field %q = %q, want %q", key, vals, want)
		}
	}
	// No commit is written as a dump of the Go value.
	if dump, ok := got["commits"]; ok {
		t.Errorf("form body has a bare commits field: %q", dump)
	}
	if strings.Contains(body, "%7B") {
		t.Errorf("form body holds a Go value dump: %s", body)
	}

	// A push with no commits has no commits fields at all.
	body, err = render(ContentTypeForm, testPushEvent(7, "refs/heads/main", testAfter))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(body, "commits") {
		t.Errorf("empty push has commits fields: %s", body)
	}
}
