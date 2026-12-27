// Package rest sends the JSON requests that the GitHub and GitLab clients share.
package rest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

const (
	requestTimeout   = 30 * time.Second
	responseBytesMax = 32 << 20
)

// Client sends requests to paths below BaseURL.
type Client struct {
	BaseURL string
	// Token is sent as a bearer token. Empty sends anonymous requests.
	Token string
	// Header is added to every request.
	Header http.Header
}

var httpClient = &http.Client{Timeout: requestTimeout}

// Call sends in as JSON, unless it is nil, and decodes the response into out,
// unless that is nil. A status of 300 or higher is an error.
func (c Client) Call(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	url := c.BaseURL + path
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return err
	}
	for name, values := range c.Header {
		req.Header[name] = values
	}
	req.Header.Set("User-Agent", "muddauber")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, responseBytesMax))
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, url, err)
	}
	if resp.StatusCode >= 300 {
		return fmt.Errorf("%s %s: %s%s", method, url, resp.Status, failureMessage(raw))
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("%s %s: decode response: %w", method, url, err)
	}
	return nil
}

// failureMessage returns the reason in an error response, or "" when there is
// none, as in an HTML page from a proxy.
func failureMessage(raw []byte) string {
	var failure struct {
		// GitLab sends an object here when it rejects a field.
		Message any    `json:"message"`
		Error   string `json:"error"`
	}
	if err := json.Unmarshal(raw, &failure); err != nil {
		return ""
	}
	if failure.Message != nil {
		return fmt.Sprintf(": %v", failure.Message)
	}
	if failure.Error != "" {
		return ": " + failure.Error
	}
	return ""
}
