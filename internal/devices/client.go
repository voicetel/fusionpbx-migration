package devices

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"fusionpbx-migration/internal/mapping"
)

// Client talks to the desk-phone provisioning API of VoiceML Apps
// (docs/DESK_PHONE_API.md there), authenticated like the tenant REST API:
// AccountSid and API key.
type Client struct {
	BaseURL    string // e.g. https://apps.voiceml.org
	AccountSid string
	APIKey     string
	HTTP       *http.Client
	Sleep      func(time.Duration) // overridable for tests
}

// apiFailure is an answer other than 2xx.
type apiFailure struct {
	status     int
	retryAfter time.Duration
	message    string
}

func (e *apiFailure) Error() string { return fmt.Sprintf("HTTP %d: %s", e.status, e.message) }

const maxAttempts = 4

// do sends one request. Every call of this API can be repeated safely, so
// throttling, server errors and lost connections are retried.
func (c *Client) do(method, path string, in, out any) error {
	var body []byte
	if in != nil {
		var err error
		if body, err = json.Marshal(in); err != nil {
			return err
		}
	}
	sleep := c.Sleep
	if sleep == nil {
		sleep = time.Sleep
	}
	wait := time.Second
	for attempt := 1; ; attempt++ {
		err := c.once(method, path, body, out)
		if err == nil {
			return nil
		}
		var f *apiFailure
		if errors.As(err, &f) && f.status != http.StatusTooManyRequests && f.status < 500 || attempt == maxAttempts {
			return fmt.Errorf("%s %s: %w", method, path, err)
		}
		if f != nil && f.retryAfter > 0 {
			sleep(min(f.retryAfter, 2*time.Minute))
		} else {
			sleep(wait)
			wait *= 2
		}
	}
}

func (c *Client) once(method, path string, body []byte, out any) error {
	req, err := http.NewRequest(method, strings.TrimRight(c.BaseURL, "/")+"/api/provisioning/"+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "fusion-migrate")
	req.SetBasicAuth(c.AccountSid, c.APIKey)
	client := c.HTTP
	if client == nil {
		client = &http.Client{Timeout: 2 * time.Minute}
	}
	resp, err := mapping.KeepMethod(client).Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		f := &apiFailure{status: resp.StatusCode, message: strings.TrimSpace(string(raw))}
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &e) == nil && e.Error != "" {
			f.message = e.Error
		}
		if len(f.message) > 200 {
			f.message = f.message[:200] + "…"
		}
		if problem := mapping.RedirectProblem(resp); problem != "" {
			f.message = problem
		}
		if n, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && n > 0 {
			f.retryAfter = time.Duration(n) * time.Second
		}
		return f
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("decoding the response: %w", err)
	}
	return nil
}

// remoteDevice is a phone the account already has.
type remoteDevice struct {
	MAC       string `json:"mac"`
	DomainSID string `json:"domain_sid"`
}

func (c *Client) list() ([]remoteDevice, error) {
	var out struct {
		Devices []remoteDevice `json:"devices"`
	}
	err := c.do("GET", "desk-phones", nil, &out)
	return out.Devices, err
}

type importResult struct {
	MAC      string   `json:"mac"`
	Result   string   `json:"result"` // created, updated, refused
	Reason   string   `json:"reason"`
	Warnings []string `json:"warnings"`
}

type importExtensionResult struct {
	DomainSID string `json:"domain_sid"`
	Username  string `json:"username"`
	Result    string `json:"result"` // saved, unchanged, refused
	Reason    string `json:"reason"`
}

type importPhoneBookResult struct {
	DomainSID string `json:"domain_sid"`
	Result    string `json:"result"` // saved, unchanged, refused
	Reason    string `json:"reason"`
}

type importResponse struct {
	Results    []importResult           `json:"results"`
	Extensions *[]importExtensionResult `json:"extensions"`
	PhoneBooks *[]importPhoneBookResult `json:"phone_books"`
	Warning    string                   `json:"warning"`
}

type importLists struct {
	extensions []ImportExtension
	phoneBooks []ImportPhoneBook
}

// importListAnswer is the phone book part of an import response.
type importListAnswer struct {
	extensions        []importExtensionResult
	phoneBooks        []importPhoneBookResult
	extensionsPresent bool
	phoneBooksPresent bool
	unsupported       bool // the server refused the list fields as unknown
}

func listAnswerFrom(out importResponse) importListAnswer {
	answer := importListAnswer{}
	if out.Extensions != nil {
		answer.extensionsPresent = true
		answer.extensions = *out.Extensions
	}
	if out.PhoneBooks != nil {
		answer.phoneBooksPresent = true
		answer.phoneBooks = *out.PhoneBooks
	}
	return answer
}

func (c *Client) postImport(in ImportPayload) (importResponse, error) {
	var out importResponse
	err := c.do("POST", "desk-phones/import", in, &out)
	return out, err
}

func (c *Client) importDevices(devices []ImportDevice) ([]importResult, string, error) {
	out, err := c.postImport(ImportPayload{Devices: devices})
	if err != nil {
		return nil, "", err
	}
	if len(out.Results) != len(devices) {
		return nil, "", fmt.Errorf("import of %d phones answered %d results", len(devices), len(out.Results))
	}
	return out.Results, out.Warning, nil
}

// importLists sends a phone-book-only import request. A VoiceML Apps that
// ignores the lists answers without them; an older one refuses the unknown
// fields with HTTP 400. Both leave the lists unapplied and are reported.
func (c *Client) importLists(extensions []ImportExtension, phoneBooks []ImportPhoneBook) (importListAnswer, string, error) {
	out, err := c.postImport(ImportPayload{Extensions: extensions, PhoneBooks: phoneBooks})
	if err != nil {
		var f *apiFailure
		if errors.As(err, &f) && f.status == http.StatusBadRequest {
			return importListAnswer{unsupported: true}, "", nil
		}
		return importListAnswer{}, "", err
	}
	return listAnswerFrom(out), out.Warning, nil
}

func (c *Client) remove(mac string) error {
	var out struct {
		Deleted bool `json:"deleted"`
	}
	return c.do("DELETE", "desk-phones/"+url.PathEscape(mac), nil, &out)
}

// setAccess sets a domain's provisioning credential; an empty password lets
// the server choose one. It returns the password in force and the safe
// zero-touch warning the answer may carry (the credential change succeeded;
// only the rescheduling of the account's zero-touch phones failed).
func (c *Client) setAccess(domainSID, username, password string) (string, string, error) {
	in := map[string]string{"username": username}
	if password != "" {
		in["password"] = password
	}
	var out struct {
		Password string `json:"password"`
		Warning  string `json:"warning"`
	}
	if err := c.do("PUT", "access/"+url.PathEscape(domainSID), in, &out); err != nil {
		return "", "", err
	}
	if out.Password == "" {
		return "", "", errors.New("the response carried no password")
	}
	return out.Password, out.Warning, nil
}
