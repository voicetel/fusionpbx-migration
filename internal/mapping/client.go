package mapping

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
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

	// MaxAttempts bounds retries of retryable failures (default 4).
	MaxAttempts int
	// Sleep is overridable for tests.
	Sleep func(time.Duration)
}

// apiPrefix is the Twilio-compatible account-scoped REST prefix.
func (c *Client) apiPrefix() string {
	return "/2010-04-01/Accounts/" + url.PathEscape(c.AccountSid)
}

func (c *Client) http() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 30 * time.Second}
}

// Post creates a resource. A create is NOT idempotent, so it is retried only
// on 429 (the request was refused, not processed) — never on a 5xx or a
// transport error, which might have created the resource.
func (c *Client) Post(path string, form url.Values) (map[string]any, error) {
	return c.do("POST", path, form, false)
}

// Update POSTs to an existing resource's URL (idempotent): retried on 429,
// 5xx and transport errors.
func (c *Client) Update(path string, form url.Values) (map[string]any, error) {
	return c.do("POST", path, form, true)
}

// Get fetches an account-relative path (optionally with query); retried
// like Update.
func (c *Client) Get(path string, query url.Values) (map[string]any, error) {
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	return c.do("GET", path, nil, true)
}

// retryable carries the server's Retry-After hint.
type retryable struct {
	err   error
	after time.Duration
}

func (r *retryable) Error() string { return r.err.Error() }
func (r *retryable) Unwrap() error { return r.err }

func (c *Client) do(method, path string, form url.Values, idempotent bool) (map[string]any, error) {
	attempts := c.MaxAttempts
	if attempts <= 0 {
		attempts = 4
	}
	sleep := c.Sleep
	if sleep == nil {
		sleep = time.Sleep
	}
	backoff := 500 * time.Millisecond
	var lastErr error
	for i := 0; i < attempts; i++ {
		out, err := c.once(method, path, form, idempotent)
		if err == nil {
			return out, nil
		}
		lastErr = err
		var r *retryable
		if !errors.As(err, &r) || i == attempts-1 {
			break
		}
		wait := backoff
		if r.after > 0 {
			wait = r.after
		}
		if wait > 30*time.Second {
			wait = 30 * time.Second
		}
		sleep(wait)
		backoff *= 2
	}
	var r *retryable
	if errors.As(lastErr, &r) {
		return nil, r.err
	}
	return nil, lastErr
}

func (c *Client) once(method, path string, form url.Values, idempotent bool) (map[string]any, error) {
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
	req.Header.Set("User-Agent", "fusion-migrate")
	req.SetBasicAuth(c.AccountSid, c.APIKey)

	resp, err := c.http().Do(req)
	if err != nil {
		err = fmt.Errorf("%s %s: %w", method, path, err)
		if idempotent {
			return nil, &retryable{err: err}
		}
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, fmt.Errorf("%s %s: reading body: %w", method, path, err)
	}

	if resp.StatusCode >= 300 {
		apiErr := apiError(method, path, resp.StatusCode, raw)
		if resp.StatusCode == http.StatusTooManyRequests || (idempotent && resp.StatusCode >= 500) {
			return nil, &retryable{err: apiErr, after: retryAfter(resp.Header.Get("Retry-After"))}
		}
		return nil, apiErr
	}

	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("%s %s: decoding response: %w", method, path, err)
	}
	return out, nil
}

func retryAfter(h string) time.Duration {
	if h == "" {
		return 0
	}
	if n, err := strconv.Atoi(strings.TrimSpace(h)); err == nil && n >= 0 {
		return time.Duration(n) * time.Second
	}
	if t, err := http.ParseTime(h); err == nil {
		return time.Until(t)
	}
	return 0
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
