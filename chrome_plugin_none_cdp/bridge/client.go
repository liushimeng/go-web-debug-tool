package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

// Client is used by the independent stdio MCP process.
type Client struct {
	baseURL string
	token   string
	http    *http.Client
}

func NewClient(baseURL, token string) *Client {
	return &Client{baseURL: baseURL, token: token, http: &http.Client{}}
}

func (c *Client) Call(ctx context.Context, path string, payload any) (Envelope, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return Envelope{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, bytes.NewReader(raw))
	if err != nil {
		return Envelope{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := c.http.Do(req)
	if err != nil {
		return Envelope{}, err
	}
	defer resp.Body.Close()
	// A full-page screenshot answers with one stitched PNG in base64, so the
	// response body can be much larger than a normal command result.
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxExtensionMessageBytes))
	if err != nil {
		return Envelope{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return Envelope{}, fmt.Errorf("bridge returned HTTP %s", resp.Status)
	}
	var envelope Envelope
	if err := json.Unmarshal(body, &envelope); err != nil {
		return Envelope{}, fmt.Errorf("decode bridge response: %w", err)
	}
	return envelope, nil
}

func ToolTimeout(tool string, args map[string]any) time.Duration {
	timeout := 90 * time.Second
	if tool == "plugin_wait_human" {
		timeout = time.Hour + 20*time.Second
		if value, ok := numberParam(args, "timeout_ms"); ok && value > 0 {
			timeout = time.Duration(value)*time.Millisecond + 20*time.Second
		}
	}
	if tool == "plugin_look_page" && args["info"] == "screenshot" && fullPageRequested(args) {
		// The bridge scrolls the tab and captures every segment before it
		// answers, which takes longer than a single visible-window capture.
		timeout = 200 * time.Second
	}
	if tool == "plugin_look_page" && args["info"] == "fetch" {
		// The fetch waits for its own params.timeout_ms in the page, so the
		// MCP round trip has to outlast it.
		if params, ok := args["params"].(map[string]any); ok {
			if value, ok := numberParam(params, "timeout_ms"); ok && value > 0 {
				if wanted := time.Duration(value)*time.Millisecond + 20*time.Second; wanted > timeout {
					timeout = wanted
				}
			}
		}
	}
	return timeout
}

// fullPageRequested reports whether a look request asks for a full-page
// screenshot.
func fullPageRequested(args map[string]any) bool {
	params, ok := args["params"].(map[string]any)
	if !ok {
		return false
	}
	full, ok := params["full_page"].(bool)
	return ok && full
}
