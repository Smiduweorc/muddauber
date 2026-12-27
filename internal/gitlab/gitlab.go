// Package gitlab reads and changes issues and merge requests through
// GitLab's REST API, on gitlab.com or a self-hosted server.
package gitlab

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Smiduweorc/muddauber/internal/rest"
	"github.com/Smiduweorc/muddauber/internal/rules"
)

const pageSize = 100

// Client works on the issues and merge requests of one project.
type Client struct{ api rest.Client }

// New returns a client for project, written as its full path: group/name or
// group/subgroup/name. An empty token sends anonymous requests, which can only
// read public projects.
func New(baseURL, project, token string) *Client {
	return &Client{rest.Client{
		BaseURL: strings.TrimSuffix(baseURL, "/") + "/projects/" + url.PathEscape(project),
		Token:   token,
	}}
}

// NewForJob returns a client that uses a CI job token, which can read merge
// requests and change nothing.
func NewForJob(baseURL, project, jobToken string) *Client {
	c := New(baseURL, project, "")
	c.api.Header = http.Header{"Job-Token": {jobToken}}
	return c
}

type item struct {
	IID         int       `json:"iid"`
	Title       string    `json:"title"`
	Description string    `json:"description"`
	State       string    `json:"state"`
	Draft       bool      `json:"draft"`
	CreatedAt   time.Time `json:"created_at"`
	Labels      []string  `json:"labels"`
	Author      struct {
		Username string `json:"username"`
		Bot      bool   `json:"bot"`
	} `json:"author"`
}

func (i item) as(kind rules.Kind) rules.Item {
	return rules.Item{
		Labels: i.Labels,
		Kind:   kind, Number: i.IID, Title: i.Title, Body: i.Description,
		Author: i.Author.Username, Bot: i.Author.Bot, Draft: i.Draft,
		Open: i.State == "opened", CreatedAt: i.CreatedAt,
	}
}

// MergeRequest returns one merge request. The number is its IID.
func (c *Client) MergeRequest(ctx context.Context, number string) (rules.Item, error) {
	var found item
	err := c.api.Call(ctx, http.MethodGet, "/merge_requests/"+url.PathEscape(number), nil, &found)
	return found.as(rules.PullRequest), err
}

// List returns one page of issues or merge requests, newest first, and whether
// there may be more. Pages count from 1. Incidents and tasks are left out.
func (c *Client) List(ctx context.Context, kind rules.Kind, page int, openOnly bool) ([]rules.Item, bool, error) {
	state := "all"
	if openOnly {
		state = "opened"
	}
	resource := "issues?issue_type=issue&"
	if kind == rules.PullRequest {
		resource = "merge_requests?"
	}
	var batch []item
	path := fmt.Sprintf("/%sstate=%s&order_by=created_at&sort=desc&per_page=%d&page=%d", resource, state, pageSize, page)
	if err := c.api.Call(ctx, http.MethodGet, path, nil, &batch); err != nil {
		return nil, false, err
	}
	items := make([]rules.Item, len(batch))
	for n, i := range batch {
		items[n] = i.as(kind)
	}
	return items, len(batch) == pageSize, nil
}

// path returns the address of an issue or merge request. They are numbered
// separately.
func path(i rules.Item) string {
	if i.Kind == rules.PullRequest {
		return fmt.Sprintf("/merge_requests/%d", i.Number)
	}
	return fmt.Sprintf("/issues/%d", i.Number)
}

// Comments returns the text of the first 100 comments.
func (c *Client) Comments(ctx context.Context, i rules.Item) ([]string, error) {
	var notes []struct {
		Body string `json:"body"`
	}
	query := fmt.Sprintf("/notes?activity_filter=only_comments&sort=asc&per_page=%d", pageSize)
	if err := c.api.Call(ctx, http.MethodGet, path(i)+query, nil, &notes); err != nil {
		return nil, err
	}
	texts := make([]string, len(notes))
	for n, note := range notes {
		texts[n] = note.Body
	}
	return texts, nil
}

// Comment posts a comment. GitLab runs any quick actions in it.
func (c *Client) Comment(ctx context.Context, i rules.Item, text string) error {
	in := map[string]string{"body": text}
	return c.api.Call(ctx, http.MethodPost, path(i)+"/notes", in, nil)
}

// Label adds labels and keeps the ones that are there. GitLab creates labels
// that do not exist.
func (c *Client) Label(ctx context.Context, i rules.Item, labels []string) error {
	in := map[string]string{"add_labels": strings.Join(labels, ",")}
	return c.api.Call(ctx, http.MethodPut, path(i), in, nil)
}

// Close closes an issue. GitLab does not record a reason, so it is ignored.
func (c *Client) Close(ctx context.Context, i rules.Item, _ string) error {
	in := map[string]string{"state_event": "close"}
	return c.api.Call(ctx, http.MethodPut, path(i), in, nil)
}
