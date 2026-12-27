package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const pullRequestRule = `
bypass:
  bots: true
  labels: [skip-template]
rules:
  - name: incomplete
    on: pull_request
    when:
      missing_sections: [Summary]
      unchecked: [I ran the tests]
    comment: Please complete the description.
    labels: [needs-info]
    fail: true
`

const pullRequestTemplate = "## Summary\n<!-- What changes? -->\n\n- [ ] I ran the tests\n"

func pullRequestRoot(t *testing.T, configPath, templatePath string) string {
	t.Helper()
	root := t.TempDir()
	for path, text := range map[string]string{configPath: pullRequestRule, templatePath: pullRequestTemplate} {
		path = filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		writeFile(t, path, text)
	}
	return root
}

func pullRequestEvent(body, state, userType string) map[string]any {
	return map[string]any{"action": "edited", "pull_request": map[string]any{
		"number": 7, "title": "t", "body": body, "state": state, "user": map[string]any{"login": "u", "type": userType},
	}}
}

const failureText = `muddauber: the description does not pass the rule "incomplete"
section "Summary" is missing or not filled in
box "I ran the tests" is not ticked
Please complete the description.
`

func TestCheckPullRequest(t *testing.T) {
	labelled := pullRequestEvent("", "open", "User")
	labelled["pull_request"].(map[string]any)["labels"] = []map[string]any{{"name": "skip-template"}}
	root := pullRequestRoot(t, ".github/muddauber.yml", ".github/PULL_REQUEST_TEMPLATE.md")
	tests := []struct {
		name           string
		event          map[string]any
		code           int
		stdout, stderr string
	}{
		{"untouched", pullRequestEvent(pullRequestTemplate, "open", "User"), 3, "pull_request\t7\tincomplete\tt\n", failureText},
		{"complete", pullRequestEvent("## Summary\nFix\n- [x] I ran the tests", "open", "User"), 0, "", ""},
		{"closed", pullRequestEvent("", "closed", "User"), 0, "", ""},
		{"bot", pullRequestEvent("", "open", "Bot"), 0, "", ""},
		{"label", labelled, 0, "", ""},
		{"issue", issueEvent("t", "", "open"), 0, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// No token and no API: a pull request from a fork has a read-only token.
			env := map[string]string{"GITHUB_EVENT_PATH": writeEvent(t, tt.event), "GITHUB_API_URL": "http://127.0.0.1:1"}
			code, stdout, stderr := runCommand(t, env, "check", "--root", root)
			if code != tt.code || stdout != tt.stdout || stderr != tt.stderr {
				t.Fatalf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
			}
		})
	}
}

func TestCheckPullRequestAnnotation(t *testing.T) {
	env := map[string]string{"GITHUB_ACTIONS": "true", "GITHUB_EVENT_PATH": writeEvent(t, pullRequestEvent("", "open", "User"))}
	root := pullRequestRoot(t, ".github/muddauber.yml", "docs/pull_request_template.md")
	_, _, stderr := runCommand(t, env, "check", "--root", root)
	want := `::error::the description does not pass the rule "incomplete"%0Asection "Summary" is missing or not filled in%0Abox "I ran the tests" is not ticked%0APlease complete the description.` + "\n"
	if stderr != failureText+want {
		t.Fatalf("stderr %q", stderr)
	}
}

func TestCheckPullRequestApplyCommentsAndFails(t *testing.T) {
	var writes []string
	env := map[string]string{
		"GITHUB_EVENT_PATH": writeEvent(t, pullRequestEvent("", "open", "User")),
		"GITHUB_REPOSITORY": "o/r", "GITHUB_API_URL": fakeGitHub(t, &writes).URL, "GITHUB_TOKEN": "secret",
	}
	root := pullRequestRoot(t, ".github/muddauber.yml", "PULL_REQUEST_TEMPLATE/feature.md")
	code, _, stderr := runCommand(t, env, "check", "--apply", "--root", root)
	want := []string{
		`POST /repos/o/r/issues/7/labels {"labels":["needs-info"]}`,
		`POST /repos/o/r/issues/7/comments {"body":"Please complete the description.\n\n\u003c!-- muddauber:incomplete --\u003e"}`,
	}
	if code != 3 || !slices.Equal(writes, want) {
		t.Fatalf("exit %d, writes %q, stderr %q", code, writes, stderr)
	}
}

func TestCheckMergeRequest(t *testing.T) {
	description, labels := pullRequestTemplate, []string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.EscapedPath() != "/projects/group%2Fapp/merge_requests/7" ||
			r.Header.Get("Job-Token") != "job" || r.Header.Get("Authorization") != "" {
			t.Errorf("unexpected request %s %s %v", r.Method, r.URL.EscapedPath(), r.Header)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"iid": 7, "title": "t", "description": description, "labels": labels, "state": "opened"})
	}))
	defer server.Close()
	// A pipeline for a fork runs in the fork, CI_PROJECT_PATH.
	env := map[string]string{
		"GITLAB_CI": "true", "CI_API_V4_URL": server.URL, "CI_JOB_TOKEN": "job", "CI_PROJECT_PATH": "someone/app",
		"CI_MERGE_REQUEST_PROJECT_PATH": "group/app", "CI_MERGE_REQUEST_IID": "7",
	}
	root := pullRequestRoot(t, ".gitlab/muddauber.yml", ".gitlab/merge_request_templates/Default.md")
	if code, stdout, stderr := runCommand(t, env, "check", "--root", root); code != 3 || stdout != "pull_request\t7\tincomplete\tt\n" || stderr != failureText {
		t.Fatalf("untouched: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	description = "## Summary\nFix\n- [x] I ran the tests"
	if code, stdout, stderr := runCommand(t, env, "check", "--root", root); code != 0 || stdout != "" || stderr != "" {
		t.Fatalf("job retried after an edit: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	description, labels = "", []string{"skip-template"}
	if code, stdout, stderr := runCommand(t, env, "check", "--root", root); code != 0 || stdout != "" || stderr != "" {
		t.Fatalf("label: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if code, _, stderr := runCommand(t, env, "check", "--apply", "--root", root); code != 2 || !strings.Contains(stderr, "scan --apply") {
		t.Fatalf("--apply: exit %d, stderr %q", code, stderr)
	}
	delete(env, "CI_MERGE_REQUEST_IID")
	if code, _, stderr := runCommand(t, env, "check", "--root", root); code != 2 || !strings.Contains(stderr, "merge request pipeline") {
		t.Fatalf("other pipeline: exit %d, stderr %q", code, stderr)
	}
}

func TestScanApplyMergeRequests(t *testing.T) {
	var requests []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		path := strings.TrimPrefix(r.URL.EscapedPath(), "/projects/group%2Fapp")
		requests = append(requests, strings.TrimSpace(r.Method+" "+path+" "+string(body)))
		if path == "/merge_requests" {
			_ = json.NewEncoder(w).Encode([]map[string]any{gitlabIssue(7, "", "opened", time.Minute)})
			return
		}
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, "[]")
		}
	}))
	defer server.Close()
	env := map[string]string{"GITLAB_CI": "true", "CI_API_V4_URL": server.URL, "CI_PROJECT_PATH": "group/app", "GITLAB_TOKEN": "secret"}
	root := pullRequestRoot(t, ".gitlab/muddauber.yml", ".gitlab/merge_request_templates/Default.md")
	code, stdout, stderr := runCommand(t, env, "scan", "--apply", "--since", "1h", "--root", root)
	if code != 0 || stdout != "pull_request\t7\tincomplete\tt\n" {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	want := []string{
		"GET /merge_requests", "GET /merge_requests/7/notes",
		`PUT /merge_requests/7 {"add_labels":"needs-info"}`,
		`POST /merge_requests/7/notes {"body":"Please complete the description.\n\n\u003c!-- muddauber:incomplete --\u003e"}`,
	}
	if !slices.Equal(requests, want) {
		t.Fatalf("requests\n%s\nwant\n%s", strings.Join(requests, "\n"), strings.Join(want, "\n"))
	}
}
