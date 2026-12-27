package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const template = "---\nname: Bug\nlabels: bug\n---\n\n# Report\n**Summary**\nWhat the bug is.\n\n- OS: [e.g. Windows]\n"

const unfilledRule = `
rules:
  - name: unfilled
    when: {unfilled_template: true}
    comment: Please fill in the template.
    labels: [needs-info]
    close: not_planned
`

func writeRoot(t *testing.T, config string) string {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, ".github", "ISSUE_TEMPLATE")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "bug.md"), template)
	writeFile(t, filepath.Join(root, ".github", "muddauber.yml"), config)
	return root
}

func writeFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeEvent(t *testing.T, event any) string {
	t.Helper()
	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "event.json")
	writeFile(t, path, string(raw))
	return path
}

func issueEvent(title, body, state string) map[string]any {
	return map[string]any{"issue": map[string]any{"number": 7, "title": title, "body": body, "state": state}}
}

func runCommand(t *testing.T, env map[string]string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code = run(t.Context(), args, func(key string) string { return env[key] }, &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestCheckMatching(t *testing.T) {
	titleRule := "rules:\n  - name: aborted\n    when: {title: 'AbortError', body: 'picker'}\n    labels: [not-a-bug]\n"
	tests := []struct {
		name, config, title, body, state, want string
	}{
		{"empty body", unfilledRule, "a", "", "open", "issue\t7\tunfilled\ta\n"},
		{"whitespace body", unfilledRule, "a", " \r\n ", "open", "issue\t7\tunfilled\ta\n"},
		{"untouched with CRLF", unfilledRule, "a", "# Report\r\n**Summary**\r\nWhat the bug is.\r\n\r\n- OS: [e.g. Windows]", "open", "issue\t7\tunfilled\ta\n"},
		{"one field filled", unfilledRule, "a", "# Report\n**Summary**\nWhat the bug is.\n\n- OS: Linux", "open", ""},
		{"already closed", unfilledRule, "a", "", "closed", ""},
		{"escape codes in title", unfilledRule, "a\x1b[2J", "", "open", "issue\t7\tunfilled\ta\\x1b[2J\n"},
		{"both patterns match", titleRule, "AbortError: x", "file picker", "open", "issue\t7\taborted\tAbortError: x\n"},
		{"one pattern of two matches", titleRule, "AbortError: x", "other", "open", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := map[string]string{"GITHUB_EVENT_PATH": writeEvent(t, issueEvent(tt.title, tt.body, tt.state))}
			code, stdout, stderr := runCommand(t, env, "check", "--root", writeRoot(t, tt.config))
			if code != 0 || stdout != tt.want {
				t.Fatalf("exit %d, stdout %q, stderr %q, want stdout %q", code, stdout, stderr, tt.want)
			}
		})
	}
}

// fakeGitHub records writes and remembers comments between requests.
func fakeGitHub(t *testing.T, writes *[]string) *httptest.Server {
	var comments []map[string]string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		if r.Header.Get("Authorization") != "Bearer secret" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"message":"Resource not accessible"}`)
			return
		}
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode(comments)
			return
		}
		*writes = append(*writes, r.Method+" "+r.URL.Path+" "+string(body))
		if strings.HasSuffix(r.URL.Path, "/comments") {
			var comment map[string]string
			if err := json.Unmarshal(body, &comment); err != nil {
				t.Error(err)
			}
			comments = append(comments, comment)
		}
		_, _ = io.WriteString(w, "{}")
	}))
	t.Cleanup(server.Close)
	return server
}

func TestCheckApply(t *testing.T) {
	var writes []string
	env := map[string]string{
		"GITHUB_EVENT_PATH": writeEvent(t, issueEvent("a", "", "open")),
		"GITHUB_REPOSITORY": "o/r",
		"GITHUB_API_URL":    fakeGitHub(t, &writes).URL,
		"GITHUB_TOKEN":      "secret",
	}
	root := writeRoot(t, unfilledRule)

	if code, _, stderr := runCommand(t, env, "check", "--root", root); code != 0 || len(writes) != 0 {
		t.Fatalf("without --apply: exit %d, writes %q, stderr %q", code, writes, stderr)
	}

	if code, _, stderr := runCommand(t, env, "check", "--apply", "--root", root); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	want := []string{
		`POST /repos/o/r/issues/7/labels {"labels":["needs-info"]}`,
		`POST /repos/o/r/issues/7/comments {"body":"Please fill in the template.\n\n\u003c!-- muddauber:unfilled --\u003e"}`,
		`PATCH /repos/o/r/issues/7 {"state":"closed","state_reason":"not_planned"}`,
	}
	if !slices.Equal(writes, want) {
		t.Fatalf("writes\n%s\nwant\n%s", strings.Join(writes, "\n"), strings.Join(want, "\n"))
	}

	writes = nil
	runCommand(t, env, "check", "--apply", "--root", root)
	if !slices.Equal(writes, []string{want[0], want[2]}) {
		t.Fatalf("a restarted job must not comment again, wrote %q", writes)
	}

	env["GITHUB_TOKEN"] = "wrong"
	code, stdout, stderr := runCommand(t, env, "check", "--apply", "--root", root)
	if code != 1 || stdout != "" || !strings.Contains(stderr, "Resource not accessible") {
		t.Fatalf("refused token: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
}

func TestScanPagesAndSkipsPullRequests(t *testing.T) {
	first := make([]map[string]any, 100)
	for i := range first {
		first[i] = map[string]any{"number": 200 - i, "title": "t", "body": ""}
	}
	first[0]["pull_request"] = map[string]any{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("scan sent %s", r.Method)
		}
		batch := first
		if r.URL.Query().Get("page") == "2" {
			batch = []map[string]any{{"number": 1, "title": "t", "body": nil}}
		}
		_ = json.NewEncoder(w).Encode(batch)
	}))
	defer server.Close()
	env := map[string]string{"GITHUB_API_URL": server.URL}
	root := writeRoot(t, unfilledRule)
	for limit, want := range map[string]int{"1": 1, "99": 99, "100": 100, "1000": 100} {
		code, stdout, stderr := runCommand(t, env, "scan", "--json", "--repo", "o/r", "--limit", limit, "--root", root)
		if got := strings.Count(stdout, "\n"); code != 0 || got != want {
			t.Errorf("limit %s: exit %d, %d issues, want %d, stderr %q", limit, code, got, want, stderr)
		}
	}
}

func TestRejected(t *testing.T) {
	event := writeEvent(t, issueEvent("a", "", "open"))
	push := writeEvent(t, map[string]any{"ref": "main"})
	tests := []struct {
		name, config, event string
		args                []string
		stderr              string
	}{
		{"unknown command", unfilledRule, event, []string{"close"}, "unknown command"},
		{"unknown flag", unfilledRule, event, []string{"scan", "--force"}, "not defined"},
		{"scan without repo", unfilledRule, event, []string{"scan", "--repo", "r"}, "owner/name"},
		{"limit zero", unfilledRule, event, []string{"scan", "--repo", "o/r", "--limit", "0"}, "--limit"},
		{"limit too high", unfilledRule, event, []string{"scan", "--repo", "o/r", "--limit", "1001"}, "--limit"},
		{"negative since", unfilledRule, event, []string{"scan", "--repo", "o/r", "--since", "-1h"}, "--since"},
		{"scan apply without since", unfilledRule, event, []string{"scan", "--apply"}, "needs --since"},
		{"scan apply without token", unfilledRule, event, []string{"scan", "--apply", "--since", "1h"}, "GITHUB_TOKEN"},
		{"scan apply without comment", "rules:\n  - name: x\n    when: {title: a}\n    close: completed\n", event, []string{"scan", "--apply", "--since", "1h"}, "needs a comment"},
		{"unknown platform", unfilledRule, event, []string{"scan", "--platform", "gitea"}, "github or gitlab"},
		{"apply without token", unfilledRule, event, []string{"check", "--apply"}, "GITHUB_TOKEN"},
		{"outside Actions", unfilledRule, "", []string{"check"}, "GITHUB_EVENT_PATH"},
		{"push event", unfilledRule, push, []string{"check"}, "not about an issue or pull request"},
		{"empty config", "", event, []string{"check"}, "no rules"},
		{"misspelled key", "rules:\n  - nmae: x\n", event, []string{"check"}, "nmae"},
		{"bad pattern", "rules:\n  - name: x\n    when: {title: '('}\n    close: completed\n", event, []string{"check"}, "line 3"},
		{"ignored template missing", "ignore_templates: [Bgu.md]" + unfilledRule, event, []string{"check"}, "Bgu.md"},
		{"unknown kind", "rules:\n  - name: x\n    on: merge_request\n    when: {title: a}\n    fail: true\n", event, []string{"check"}, "issue or pull_request"},
		{"fail on an issue", "rules:\n  - name: x\n    when: {title: a}\n    fail: true\n", event, []string{"check"}, "fail needs on"},
		{"close a pull request", "rules:\n  - name: x\n    on: pull_request\n    when: {title: a}\n    close: completed\n", event, []string{"check"}, "only for issues"},
		{"section not in template", "rules:\n  - name: x\n    when: {missing_sections: [Sumary]}\n    labels: [a]\n", event, []string{"check"}, "Sumary"},
		{"box not in template", "rules:\n  - name: x\n    when: {unchecked: [Tested]}\n    labels: [a]\n", event, []string{"check"}, "Tested"},
		{"pull request template missing", "pull_request_templates: nope.md\nrules:\n  - name: x\n    on: pull_request\n    when: {missing_sections: [A]}\n    fail: true\n", event, []string{"check"}, "nope.md"},
		{"unfilled without template", "rules:\n  - name: x\n    on: pull_request\n    when: {unfilled_template: true}\n    fail: true\n", event, []string{"check"}, "no .md templates"},
		{"bypass for everyone", "bypass: {authors: ['*']}\nrules:\n  - name: x\n    when: {title: a}\n    labels: [a]\n", event, []string{"check"}, "exempt everyone"},
		{"misspelled bypass", "rules:\n  - name: x\n    when: {title: a}\n    labels: [a]\n    bypass: {bot: true}\n", event, []string{"check"}, "bot"},
		{"no conditions", "rules:\n  - name: x\n    close: completed\n", event, []string{"check"}, "no conditions"},
		{"no action", "rules:\n  - name: x\n    when: {title: a}\n", event, []string{"check"}, "does nothing"},
		{"bad close reason", "rules:\n  - name: x\n    when: {title: a}\n    close: spam\n", event, []string{"check"}, "not_planned or completed"},
		{"name breaks marker", "rules:\n  - name: 'x -->'\n    when: {title: a}\n    close: completed\n", event, []string{"check"}, "hyphens"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := map[string]string{"GITHUB_EVENT_PATH": tt.event, "GITHUB_REPOSITORY": "o/r", "GITHUB_API_URL": "http://127.0.0.1:1"}
			args := tt.args
			if args[0] != "close" {
				args = append(args, "--root", writeRoot(t, tt.config))
			}
			code, stdout, stderr := runCommand(t, env, args...)
			if code != 2 || stdout != "" || !strings.Contains(stderr, tt.stderr) {
				t.Fatalf("exit %d, stdout %q, stderr %q, want exit 2 and %q", code, stdout, stderr, tt.stderr)
			}
		})
	}
}

func TestHelpAndVersion(t *testing.T) {
	for _, args := range [][]string{nil, {"--help"}, {"help"}, {"check", "--help"}} {
		if code, stdout, stderr := runCommand(t, nil, args...); code != 0 || stdout != usage || stderr != "" {
			t.Errorf("%q: exit %d, stdout %q, stderr %q", args, code, stdout, stderr)
		}
	}
	version = "v1.2.3"
	t.Cleanup(func() { version = "" })
	if code, stdout, _ := runCommand(t, nil, "--version"); code != 0 || stdout != "muddauber v1.2.3\n" {
		t.Errorf("--version: exit %d, stdout %q", code, stdout)
	}
}
