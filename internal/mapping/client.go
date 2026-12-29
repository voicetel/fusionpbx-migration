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
// (AccountSid : API key). A path that starts with /v1/ is one of the Voice v1
// API, which takes the account from the authentication.
type Client struct {
	BaseURL    string // e.g. https://node.example.com
	AccountSid string
	APIKey     string
	HTTP       *http.Client

	// MaxAttempts bounds retries of retryable failures (default 4).
	MaxAttempts int
	// MinInterval spaces requests out (0 = no pacing).
	MinInterval time.Duration
	last        time.Time

	// Sleep is overridable for tests.
	Sleep func(time.Duration)
}

// apiPrefix is the Twilio-compatible account-scoped REST prefix.
func (c *Client) apiPrefix() string {
	return "/2010-04-01/Accounts/" + url.PathEscape(c.AccountSid)
}

// v1Prefix starts the paths of the Voice v1 API.
const v1Prefix = "/v1/"

// absolute is the server path of a client path. The 2010-04-01 API answers in
// XML unless the path ends in .json, whatever the Accept header says; the v1
// API knows JSON only.
func (c *Client) absolute(path string) string {
	if strings.HasPrefix(path, v1Prefix) {
		return path
	}
	path, query, found := strings.Cut(path, "?")
	path = c.apiPrefix() + strings.TrimSuffix(path, ".json") + ".json"
	if found {
		path += "?" + query
	}
	return path
}

// nextPage is the client path of a list's next page, "" after the last one.
// The v1 API names Twilio's host in its links, so only their path counts.
func (c *Client) nextPage(resp map[string]any) (string, error) {
	uri, _ := resp["next_page_uri"].(string)
	if meta, ok := resp["meta"].(map[string]any); ok {
		uri, _ = meta["next_page_url"].(string)
	}
	if uri == "" {
		return "", nil
	}
	if u, err := url.Parse(uri); err == nil && strings.HasPrefix(u.Path, v1Prefix) {
		return u.RequestURI(), nil
	}
	rel, ok := strings.CutPrefix(uri, c.apiPrefix())
	if !ok {
		return "", fmt.Errorf("next page %q is outside this account", uri)
	}
	return rel, nil
}

func (c *Client) http() *http.Client {
	if c.HTTP != nil {
		return KeepMethod(c.HTTP)
	}
	return KeepMethod(&http.Client{Timeout: 30 * time.Second})
}

// KeepMethod is client without the redirects that change the method. Go
// repeats a POST or DELETE as a GET after a 301, 302 or 303, and the answer to
// that read would pass for a change that was never made. Such a redirect is
// the response instead; RedirectProblem describes it.
func KeepMethod(client *http.Client) *http.Client {
	out := *client
	out.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if req.Method != via[0].Method {
			return http.ErrUseLastResponse
		}
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		return nil
	}
	return &out
}

// RedirectProblem says where a redirect that was not followed leads, "" for
// any other response.
func RedirectProblem(resp *http.Response) string {
	if resp.StatusCode/100 != 3 {
		return ""
	}
	to, err := resp.Location()
	if err != nil {
		return ""
	}
	return fmt.Sprintf("redirected to %s; nothing was changed, use the address of the server itself", to.Redacted())
}

// Create makes a resource. It is retried only on 429 (the request was
// refused, not processed): a 5xx or a transport error might have created
// the resource, and the caller has to find out. The idempotency key covers
// repeats that reach the same VoiceML node.
func (c *Client) Create(path string, form url.Values, idempotencyKey string) (map[string]any, error) {
	return c.do("POST", path, form, false, idempotencyKey)
}

// Update POSTs to an existing resource's URL (idempotent): retried on 429,
// 5xx and transport errors.
func (c *Client) Update(path string, form url.Values) (map[string]any, error) {
	return c.do("POST", path, form, true, "")
}

// Delete removes a resource (idempotent, retried like Update). A missing
// one is a 404 APIError.
func (c *Client) Delete(path string) error {
	_, err := c.do("DELETE", path, nil, true, "")
	return err
}

// Get fetches an account-relative path (optionally with query); retried
// like Update.
func (c *Client) Get(path string, query url.Values) (map[string]any, error) {
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	return c.do("GET", path, nil, true, "")
}

// maxPages bounds a list walk (1000 rows a page).
const maxPages = 1000

// List returns every row of a collection, following the links to the next page. key
// names the array in the response.
func (c *Client) List(path, key string) ([]map[string]any, error) {
	var out []map[string]any
	next := path + "?PageSize=1000"
	for range maxPages {
		resp, err := c.Get(next, nil)
		if err != nil {
			return nil, err
		}
		rows, ok := resp[key].([]any)
		if _, present := resp[key]; !ok && (!present || resp[key] != nil) {
			return nil, fmt.Errorf("GET %s: response has no %q list", path, key)
		}
		for _, r := range rows {
			if row, ok := r.(map[string]any); ok {
				out = append(out, row)
			}
		}
		if next, err = c.nextPage(resp); err != nil {
			return nil, fmt.Errorf("GET %s: %w", path, err)
		}
		if next == "" {
			return out, nil
		}
	}
	return nil, fmt.Errorf("GET %s: more than %d pages", path, maxPages)
}

// retryable carries the server's Retry-After hint.
type retryable struct {
	err   error
	after time.Duration
}

func (r *retryable) Error() string { return r.err.Error() }
func (r *retryable) Unwrap() error { return r.err }

func (c *Client) do(method, path string, form url.Values, idempotent bool, key string) (map[string]any, error) {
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
		if c.MinInterval > 0 {
			if wait := c.MinInterval - time.Since(c.last); wait > 0 {
				sleep(wait)
			}
			c.last = time.Now()
		}
		out, err := c.once(method, path, form, idempotent, key)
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

func (c *Client) once(method, path string, form url.Values, idempotent bool, key string) (map[string]any, error) {
	full := strings.TrimRight(c.BaseURL, "/") + c.absolute(path)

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
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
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
		if problem := RedirectProblem(resp); problem != "" {
			return nil, &APIError{Method: method, Path: path, Status: resp.StatusCode, Message: problem}
		}
		apiErr := apiError(method, path, resp.StatusCode, raw)
		if resp.StatusCode == http.StatusTooManyRequests || (idempotent && resp.StatusCode >= 500) {
			return nil, &retryable{err: apiErr, after: retryAfter(resp.Header.Get("Retry-After"))}
		}
		return nil, apiErr
	}

	if method == "DELETE" {
		return nil, nil // 204, no body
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

// APIError is a refusal or failure the platform answered with.
type APIError struct {
	Method, Path string
	Status       int
	Code         int    // VoiceML (Twilio) error code; 0 when the body had none
	Message      string // or a snippet of an unrecognized body
}

func (e *APIError) Error() string {
	if e.Code == 0 {
		return fmt.Sprintf("%s %s: HTTP %d: %s", e.Method, e.Path, e.Status, e.Message)
	}
	return fmt.Sprintf("%s %s: HTTP %d, error %d: %s", e.Method, e.Path, e.Status, e.Code, e.Message)
}

// apiError builds an error from a Twilio-shaped error body
// ({"code":20001,"message":"…"}) when possible.
func apiError(method, path string, status int, raw []byte) error {
	out := &APIError{Method: method, Path: path, Status: status}
	var e struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &e) == nil && (e.Code != 0 || e.Message != "") {
		out.Code, out.Message = e.Code, e.Message
		return out
	}
	out.Message = string(raw)
	if len(out.Message) > 200 {
		out.Message = out.Message[:200] + "…"
	}
	return out
}
