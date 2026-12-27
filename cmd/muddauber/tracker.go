package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Smiduweorc/muddauber/internal/github"
	"github.com/Smiduweorc/muddauber/internal/gitlab"
	"github.com/Smiduweorc/muddauber/internal/rules"
)

// A tracker holds the issues and pull requests of one GitHub repository or GitLab project.
type tracker interface {
	List(ctx context.Context, kind rules.Kind, page int, openOnly bool) (items []rules.Item, more bool, err error)
	Comments(ctx context.Context, i rules.Item) ([]string, error)
	Comment(ctx context.Context, i rules.Item, text string) error
	Label(ctx context.Context, i rules.Item, labels []string) error
	Close(ctx context.Context, i rules.Item, reason string) error
}

// A platform is what differs between GitHub and GitLab outside their APIs.
type platform struct {
	config               string
	issueTemplates       string
	pullRequestTemplates []string
	repo                 *regexp.Regexp
	repoForm             string
	repoEnv              string
	tokenEnv             string
	urlEnv               string
	url                  string
	connect              func(baseURL, repo, token string) tracker
}

var platforms = map[string]platform{
	"github": {
		config:         ".github/muddauber.yml",
		issueTemplates: ".github/ISSUE_TEMPLATE",
		pullRequestTemplates: []string{
			".github/pull_request_template.md", "pull_request_template.md", "docs/pull_request_template.md",
			".github/PULL_REQUEST_TEMPLATE", "PULL_REQUEST_TEMPLATE", "docs/PULL_REQUEST_TEMPLATE",
		},
		repo:     regexp.MustCompile(`^[A-Za-z0-9-]+/[A-Za-z0-9._-]+$`),
		repoForm: "owner/name",
		repoEnv:  "GITHUB_REPOSITORY",
		tokenEnv: "GITHUB_TOKEN",
		urlEnv:   "GITHUB_API_URL",
		url:      "https://api.github.com",
		connect:  func(baseURL, repo, token string) tracker { return github.New(baseURL, repo, token) },
	},
	"gitlab": {
		config:               ".gitlab/muddauber.yml",
		issueTemplates:       ".gitlab/issue_templates",
		pullRequestTemplates: []string{".gitlab/merge_request_templates"},
		repo:                 regexp.MustCompile(`^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)+$`),
		repoForm:             "group/name",
		repoEnv:              "CI_PROJECT_PATH",
		tokenEnv:             "GITLAB_TOKEN",
		urlEnv:               "CI_API_V4_URL",
		url:                  "https://gitlab.com/api/v4",
		connect:              func(baseURL, repo, token string) tracker { return gitlab.New(baseURL, repo, token) },
	},
}

// open connects to repo, or to the repository the CI job runs in when repo is
// empty.
func (p platform) open(repo string, apply bool, getenv func(string) string) (tracker, error) {
	if repo == "" {
		repo = getenv(p.repoEnv)
	}
	if !p.repo.MatchString(repo) {
		return nil, usageError{fmt.Errorf("--repo must be %s, got %q", p.repoForm, repo)}
	}
	token := getenv(p.tokenEnv)
	if apply && token == "" {
		return nil, usageError{fmt.Errorf("--apply needs %s with write access to issues and pull requests", p.tokenEnv)}
	}
	return p.connect(p.baseURL(getenv), repo, token), nil
}

func (p platform) baseURL(getenv func(string) string) string {
	if set := getenv(p.urlEnv); set != "" {
		return set
	}
	return p.url
}

// recentItems returns up to limit items of a kind, newest first. With a cutoff
// it returns those created since then, and fails if there are more than limit.
func recentItems(ctx context.Context, t tracker, kind rules.Kind, limit int, cutoff time.Time, openOnly bool) ([]rules.Item, error) {
	var recent []rules.Item
	for page, more := 1, true; more; page++ {
		var batch []rules.Item
		var err error
		batch, more, err = t.List(ctx, kind, page, openOnly)
		if err != nil {
			return nil, err
		}
		for _, i := range batch {
			if i.CreatedAt.Before(cutoff) {
				return recent, nil
			}
			if len(recent) == limit {
				if cutoff.IsZero() {
					return recent, nil
				}
				return nil, fmt.Errorf("more than %d in the --since window: raise --limit or shorten --since", limit)
			}
			recent = append(recent, i)
		}
	}
	return recent, nil
}

func marker(r rules.Rule) string { return "<!-- muddauber:" + r.Name + " -->" }

// handled reports whether the rule has commented on the item before.
func handled(ctx context.Context, t tracker, i rules.Item, r rules.Rule) (bool, error) {
	comments, err := t.Comments(ctx, i)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(comments, func(text string) bool {
		return strings.Contains(text, marker(r))
	}), nil
}

// apply carries out a rule. The comment comes after the labels, because scan
// skips an item that has it, and before closing, so that no issue is closed
// without an explanation. skipComment is for an item that already has it.
func apply(ctx context.Context, t tracker, i rules.Item, r rules.Rule, skipComment bool) error {
	if len(r.Labels) > 0 {
		if err := t.Label(ctx, i, r.Labels); err != nil {
			return err
		}
	}
	if r.Comment != "" && !skipComment {
		if err := t.Comment(ctx, i, strings.TrimSpace(r.Comment)+"\n\n"+marker(r)); err != nil {
			return err
		}
	}
	if r.Close != "" {
		return t.Close(ctx, i, r.Close)
	}
	return nil
}

// checkRepeatable rejects rules that scan --apply would carry out again on
// every run: the comment is how it recognizes an item it has handled.
func checkRepeatable(cfg rules.Config) error {
	for _, r := range cfg.Rules {
		if r.Comment == "" && changes(r) {
			return usageError{fmt.Errorf("rule %q needs a comment to be used with scan --apply", r.Name)}
		}
	}
	return nil
}

// changes reports whether apply would do anything for the rule.
func changes(r rules.Rule) bool {
	return r.Comment != "" || len(r.Labels) > 0 || r.Close != ""
}

// currentItem returns the issue or pull request that the CI job runs for.
func currentItem(ctx context.Context, platformName string, getenv func(string) string) (rules.Item, error) {
	if platformName == "gitlab" {
		return currentMergeRequest(ctx, getenv)
	}
	path := getenv("GITHUB_EVENT_PATH")
	if path == "" {
		return rules.Item{}, usageError{errors.New("GITHUB_EVENT_PATH is not set: check runs inside GitHub Actions or GitLab CI, use scan elsewhere")}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return rules.Item{}, fmt.Errorf("read event: %w", err)
	}
	i, err := github.ParseEvent(raw)
	if errors.Is(err, github.ErrOtherEvent) {
		return rules.Item{}, usageError{err}
	} else if err != nil {
		return rules.Item{}, fmt.Errorf("parse event %s: %w", path, err)
	}
	return i, nil
}

// currentMergeRequest asks the API, because CI_MERGE_REQUEST_DESCRIPTION is cut
// off at 2700 characters.
func currentMergeRequest(ctx context.Context, getenv func(string) string) (rules.Item, error) {
	project, number := getenv("CI_MERGE_REQUEST_PROJECT_PATH"), getenv("CI_MERGE_REQUEST_IID")
	if project == "" || number == "" {
		return rules.Item{}, usageError{errors.New("this is not a merge request pipeline: run check in a job with the rule $CI_PIPELINE_SOURCE == \"merge_request_event\"")}
	}
	client := gitlab.NewForJob(platforms["gitlab"].baseURL(getenv), project, getenv("CI_JOB_TOKEN"))
	i, err := client.MergeRequest(ctx, number)
	if err != nil {
		return rules.Item{}, fmt.Errorf("read merge request: %w", err)
	}
	return i, nil
}
