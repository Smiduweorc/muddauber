// Package github reads and changes issues and pull requests
// through GitHub's REST API.
package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/Smiduweorc/muddauber/internal/rest"
	"github.com/Smiduweorc/muddauber/internal/rules"
)

const pageSize = 100

// Client works on the issues and pull requests of one repository.
type Client struct{ api rest.Client }

// New returns a client for repo, written owner/name. An empty token sends
// anonymous requests, which can only read public repositories.
func New(baseURL, repo, token string) *Client {
	return &Client{rest.Client{
		BaseURL: strings.TrimSuffix(baseURL, "/") + "/repos/" + repo,
		Token:   token,
		Header: http.Header{
			"Accept":               {"application/vnd.github+json"},
			"X-Github-Api-Version": {"2022-11-28"},
		},
	}}
}

type item struct {
	Number      int             `json:"number"`
	Title       string          `json:"title"`
	Body        string          `json:"body"`
	State       string          `json:"state"`
	Draft       bool            `json:"draft"`
	CreatedAt   time.Time       `json:"created_at"`
	PullRequest json.RawMessage `json:"pull_request"`
	Labels      []struct {
		Name string `json:"name"`
	} `json:"labels"`
	User struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"user"`
}

func (i item) as(kind rules.Kind) rules.Item {
	labels := make([]string, len(i.Labels))
	for n, label := range i.Labels {
		labels[n] = label.Name
	}
	return rules.Item{
		Labels: labels,
		Kind:   kind, Number: i.Number, Title: i.Title, Body: i.Body,
		Author: i.User.Login, Bot: i.User.Type == "Bot", Draft: i.Draft,
		Open: i.State == "open", CreatedAt: i.CreatedAt,
	}
}

// ErrOtherEvent is returned by ParseEvent for an event about something else.
var ErrOtherEvent = errors.New("this event is not about an issue or pull request: run check on 'issues' or 'pull_request' events")

// ParseEvent returns the issue or pull request in a GitHub Actions event file.
func ParseEvent(raw []byte) (rules.Item, error) {
	var event struct {
		Issue       *item `json:"issue"`
		PullRequest *item `json:"pull_request"`
	}
	if err := json.Unmarshal(raw, &event); err != nil {
		return rules.Item{}, err
	}
	if event.PullRequest != nil {
		return event.PullRequest.as(rules.PullRequest), nil
	}
	// A comment on a pull request is an event with an issue in it.
	if event.Issue != nil && event.Issue.PullRequest == nil {
		return event.Issue.as(rules.Issue), nil
	}
	return rules.Item{}, ErrOtherEvent
}

// List returns one page of issues or pull requests, newest first, and whether
// there may be more. Pages count from 1.
func (c *Client) List(ctx context.Context, kind rules.Kind, page int, openOnly bool) ([]rules.Item, bool, error) {
	state := "all"
	if openOnly {
		state = "open"
	}
	resource := "issues"
	if kind == rules.PullRequest {
		resource = "pulls"
	}
	var batch []item
	path := fmt.Sprintf("/%s?state=%s&sort=created&direction=desc&per_page=%d&page=%d", resource, state, pageSize, page)
	if err := c.api.Call(ctx, http.MethodGet, path, nil, &batch); err != nil {
		return nil, false, err
	}
	var items []rules.Item
	for _, i := range batch {
		// The issues endpoint lists pull requests too.
		if i.PullRequest == nil {
			items = append(items, i.as(kind))
		}
	}
	return items, len(batch) == pageSize, nil
}

// Comments returns the text of the first 100 comments on an issue or pull
// request. GitHub uses the same endpoints for both.
func (c *Client) Comments(ctx context.Context, i rules.Item) ([]string, error) {
	var comments []struct {
		Body string `json:"body"`
	}
	path := fmt.Sprintf("/issues/%d/comments?per_page=%d", i.Number, pageSize)
	if err := c.api.Call(ctx, http.MethodGet, path, nil, &comments); err != nil {
		return nil, err
	}
	texts := make([]string, len(comments))
	for n, comment := range comments {
		texts[n] = comment.Body
	}
	return texts, nil
}

// Comment posts a comment.
func (c *Client) Comment(ctx context.Context, i rules.Item, text string) error {
	in := map[string]string{"body": text}
	return c.api.Call(ctx, http.MethodPost, fmt.Sprintf("/issues/%d/comments", i.Number), in, nil)
}

// Label adds labels and keeps the ones that are there.
func (c *Client) Label(ctx context.Context, i rules.Item, labels []string) error {
	in := map[string][]string{"labels": labels}
	return c.api.Call(ctx, http.MethodPost, fmt.Sprintf("/issues/%d/labels", i.Number), in, nil)
}

// Close closes an issue. The reason is not_planned or completed.
func (c *Client) Close(ctx context.Context, i rules.Item, reason string) error {
	in := map[string]string{"state": "closed", "state_reason": reason}
	return c.api.Call(ctx, http.MethodPatch, fmt.Sprintf("/issues/%d", i.Number), in, nil)
}
