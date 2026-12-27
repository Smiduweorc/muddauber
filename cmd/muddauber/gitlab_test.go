package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fakeGitLab serves the issues of group/sub/app and records writes.
type fakeGitLab struct {
	issues    []map[string]any
	notes     map[string][]map[string]string
	writes    []string
	failClose string // number of an issue that cannot be closed
}

func (f *fakeGitLab) start(t *testing.T) map[string]string {
	t.Helper()
	f.notes = map[string][]map[string]string{}
	const prefix = "/api/v4/projects/group%2Fsub%2Fapp/issues"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rest, found := strings.CutPrefix(r.URL.EscapedPath(), prefix)
		if !found || r.Header.Get("Authorization") != "Bearer secret" {
			t.Errorf("unexpected request %s, authorization %q", r.URL, r.Header.Get("Authorization"))
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		number, isNotes := strings.CutSuffix(strings.TrimPrefix(rest, "/"), "/notes")
		if r.Method != http.MethodGet {
			f.writes = append(f.writes, r.Method+" "+rest+" "+string(body))
		}
		switch {
		case rest == "":
			f.list(w, r)
		case r.Method == http.MethodGet && isNotes:
			_ = json.NewEncoder(w).Encode(f.notes[number])
		case isNotes:
			var note map[string]string
			if err := json.Unmarshal(body, &note); err != nil {
				t.Error(err)
			}
			f.notes[number] = append(f.notes[number], note)
			_, _ = io.WriteString(w, "{}")
		case number == f.failClose:
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"message":"403 Forbidden"}`)
		default:
			_, _ = io.WriteString(w, "{}")
		}
	}))
	t.Cleanup(server.Close)
	return map[string]string{
		"GITLAB_CI": "true", "CI_PROJECT_PATH": "group/sub/app",
		"CI_API_V4_URL": server.URL + "/api/v4", "GITLAB_TOKEN": "secret",
	}
}

func (f *fakeGitLab) list(w http.ResponseWriter, r *http.Request) {
	matching := []map[string]any{}
	for _, i := range f.issues {
		if state := r.URL.Query().Get("state"); state == "all" || state == i["state"] {
			matching = append(matching, i)
		}
	}
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	start := min((page-1)*100, len(matching))
	_ = json.NewEncoder(w).Encode(matching[start:min(start+100, len(matching))])
}

func gitlabIssue(number int, description any, state string, age time.Duration) map[string]any {
	return map[string]any{
		"id": 9000 + number, "iid": number, "title": "t", "description": description,
		"state": state, "created_at": time.Now().Add(-age).Format(time.RFC3339Nano),
	}
}

func gitlabRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, ".gitlab", "issue_templates")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "Bug.md"), "## Summary\n\nSee /etc/app\n\n/label ~bug\n/confidential\n")
	writeFile(t, filepath.Join(root, ".gitlab", "muddauber.yml"), unfilledRule)
	return root
}

func TestGitLabScanMatchesTemplateWithoutQuickActions(t *testing.T) {
	fake := fakeGitLab{issues: []map[string]any{
		gitlabIssue(5, "## Summary\n\nSee /etc/app", "opened", time.Hour),
		gitlabIssue(4, "## Summary\n\nSee /etc/app\n\n/label ~bug\n/confidential", "opened", time.Hour),
		gitlabIssue(3, "## Summary\n\nIt crashes", "opened", time.Hour),
		gitlabIssue(2, nil, "closed", time.Hour),
		gitlabIssue(1, "## Summary", "opened", time.Hour),
	}}
	code, stdout, stderr := runCommand(t, fake.start(t), "scan", "--root", gitlabRoot(t))
	if want := "issue\t5\tunfilled\tt\nissue\t4\tunfilled\tt\nissue\t2\tunfilled\tt\n"; code != 0 || stdout != want || len(fake.writes) != 0 {
		t.Fatalf("exit %d, stdout %q, writes %q, stderr %q", code, stdout, fake.writes, stderr)
	}
}

func TestGitLabScanApply(t *testing.T) {
	fake := fakeGitLab{issues: []map[string]any{
		gitlabIssue(4, "", "opened", time.Minute),
		gitlabIssue(3, "", "closed", time.Minute),
		gitlabIssue(2, "", "opened", 59*time.Minute),
		gitlabIssue(1, "", "opened", 61*time.Minute),
	}}
	env := fake.start(t)
	args := []string{"scan", "--apply", "--since", "1h", "--root", gitlabRoot(t)}
	code, stdout, stderr := runCommand(t, env, args...)
	if want := "issue\t4\tunfilled\tt\nissue\t2\tunfilled\tt\n"; code != 0 || stdout != want {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	want := []string{
		`PUT /4 {"add_labels":"needs-info"}`,
		`POST /4/notes {"body":"Please fill in the template.\n\n\u003c!-- muddauber:unfilled --\u003e"}`,
		`PUT /4 {"state_event":"close"}`,
		`PUT /2 {"add_labels":"needs-info"}`,
		`POST /2/notes {"body":"Please fill in the template.\n\n\u003c!-- muddauber:unfilled --\u003e"}`,
		`PUT /2 {"state_event":"close"}`,
	}
	if !slices.Equal(fake.writes, want) {
		t.Fatalf("writes\n%s\nwant\n%s", strings.Join(fake.writes, "\n"), strings.Join(want, "\n"))
	}

	// The fake still lists both as open, as if a maintainer had reopened them.
	fake.writes = nil
	code, stdout, stderr = runCommand(t, env, args...)
	if code != 0 || stdout != "" || len(fake.writes) != 0 {
		t.Fatalf("reopened issues: exit %d, stdout %q, writes %q, stderr %q", code, stdout, fake.writes, stderr)
	}
}

func TestScanApplyContinuesAfterFailure(t *testing.T) {
	fake := fakeGitLab{failClose: "2", issues: []map[string]any{
		gitlabIssue(2, "", "opened", time.Minute),
		gitlabIssue(1, "", "opened", time.Minute),
	}}
	code, stdout, stderr := runCommand(t, fake.start(t), "scan", "--apply", "--since", "1h", "--root", gitlabRoot(t))
	if code != 1 || stdout != "issue\t1\tunfilled\tt\n" || !strings.Contains(stderr, "issue 2") || !strings.Contains(stderr, "403 Forbidden") {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	// GitLab refuses labels on merge requests from a token below Developer. A
	// comment would make the next run skip the item.
	if len(fake.notes["2"]) != 0 {
		t.Fatalf("commented on an issue it could not label: %q", fake.notes["2"])
	}
}

func TestScanSinceLimit(t *testing.T) {
	var fake fakeGitLab
	for n := 101; n > 0; n-- {
		fake.issues = append(fake.issues, gitlabIssue(n, "", "opened", time.Minute))
	}
	env := fake.start(t)
	root := gitlabRoot(t)
	code, _, stderr := runCommand(t, env, "scan", "--apply", "--since", "1h", "--limit", "100", "--root", root)
	if code != 1 || len(fake.writes) != 0 || !strings.Contains(stderr, "raise --limit") {
		t.Fatalf("one over: exit %d, %d writes, stderr %q", code, len(fake.writes), stderr)
	}
	code, stdout, stderr := runCommand(t, env, "scan", "--since", "1h", "--limit", "101", "--root", root)
	if code != 0 || strings.Count(stdout, "\n") != 101 {
		t.Fatalf("at the limit: exit %d, %d lines, stderr %q", code, strings.Count(stdout, "\n"), stderr)
	}
}

// gitlab-org/cli has a "Maintainer Onboarding" checklist, submitted as it is.
func TestIgnoredTemplateDoesNotMatch(t *testing.T) {
	fake := fakeGitLab{issues: []map[string]any{
		gitlabIssue(2, "- [ ] Join the channel", "opened", time.Hour),
		gitlabIssue(1, "## Summary\n\nSee /etc/app", "opened", time.Hour),
	}}
	env := fake.start(t)
	root := gitlabRoot(t)
	writeFile(t, filepath.Join(root, ".gitlab", "issue_templates", "Onboarding.md"), "- [ ] Join the channel\n")
	if _, stdout, stderr := runCommand(t, env, "scan", "--root", root); stdout != "issue\t2\tunfilled\tt\nissue\t1\tunfilled\tt\n" {
		t.Fatalf("not ignored: stdout %q, stderr %q", stdout, stderr)
	}
	writeFile(t, filepath.Join(root, ".gitlab", "muddauber.yml"), "ignore_templates: [Onboarding.md]"+unfilledRule)
	if _, stdout, stderr := runCommand(t, env, "scan", "--root", root); stdout != "issue\t1\tunfilled\tt\n" {
		t.Fatalf("ignored: stdout %q, stderr %q", stdout, stderr)
	}
}
