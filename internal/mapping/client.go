package mapping

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Client is a minimal VoiceML tenant REST client: form-encoded POST/GET
// against /2010-04-01/Accounts/{AccountSid}, authenticated with HTTP Basic
// (AccountSid : API key). It only needs create/update/list — the migration
// never deletes.
type Client struct {
	BaseURL    string // e.g. https://node.us.voiceml.voicetel.com
	AccountSid string
	APIKey     string
	HTTP       *http.Client
}

// apiPrefix is the Twilio-compatible account-scoped REST prefix.
func (c *Client) apiPrefix() string {
	return "/2010-04-01/Accounts/" + c.AccountSid
}

func (c *Client) http() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 30 * time.Second}
}

// Post sends a form-encoded POST to an account-relative path and returns
// the decoded JSON body.
func (c *Client) Post(path string, form url.Values) (map[string]any, error) {
	return c.do("POST", path, form)
}

// Get fetches an account-relative path (optionally with query) and returns
// the decoded JSON body.
func (c *Client) Get(path string, query url.Values) (map[string]any, error) {
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	return c.do("GET", path, nil)
}

func (c *Client) do(method, path string, form url.Values) (map[string]any, error) {
	full := strings.TrimRight(c.BaseURL, "/") + c.apiPrefix() + path

	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequest(method, full, body)
	if err != nil {
		return nil, err
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	req.Header.Set("Accept", "application/json")
	req.SetBasicAuth(c.AccountSid, c.APIKey)

	resp, err := c.http().Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, fmt.Errorf("%s %s: reading body: %w", method, path, err)
	}

	if resp.StatusCode >= 300 {
		return nil, apiError(method, path, resp.StatusCode, raw)
	}

	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("%s %s: decoding response: %w", method, path, err)
	}
	return out, nil
}

// apiError builds an error from a Twilio-shaped error body
// ({"code":20001,"message":"…"}) when possible.
func apiError(method, path string, status int, raw []byte) error {
	var e struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &e) == nil && (e.Code != 0 || e.Message != "") {
		return fmt.Errorf("%s %s: HTTP %d, error %d: %s", method, path, status, e.Code, e.Message)
	}
	snippet := string(raw)
	if len(snippet) > 200 {
		snippet = snippet[:200] + "…"
	}
	return fmt.Errorf("%s %s: HTTP %d: %s", method, path, status, snippet)
}
