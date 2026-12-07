// Package cloudflare sets up the tunnel, DNS and Access for "askpw cloudflare up|status|down".
package cloudflare

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/s8a-uk/web-askpass/internal/msg"
)

const defaultBase = "https://api.cloudflare.com/client/v4"

// Client calls the Cloudflare API and prints progress to out.
type Client struct {
	base, token, account string // account is CLOUDFLARE_ACCOUNT_ID; empty means the zone's owner
	ua                   string
	http                 *http.Client
	out                  io.Writer
}

// apiURLEnv names the variable that replaces the API URL. It is set only in test builds,
// so a release binary never sends the API token anywhere else.
var apiURLEnv string

var accountID = regexp.MustCompile(`^[0-9a-f]{32}$`)

// NewClient reads CLOUDFLARE_API_TOKEN and CLOUDFLARE_ACCOUNT_ID with getenv.
func NewClient(getenv func(string) string, version string, out io.Writer) (*Client, error) {
	base := ""
	if apiURLEnv != "" {
		base = getenv(apiURLEnv)
	}
	c := &Client{
		base:    strings.TrimSuffix(base, "/"),
		token:   getenv("CLOUDFLARE_API_TOKEN"),
		account: getenv("CLOUDFLARE_ACCOUNT_ID"),
		ua:      "askpw/" + version,
		// No redirects: the token must go to the API only.
		http: &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		out:  out,
	}
	if c.token == "" {
		return nil, errors.New(msg.T("cloudflare.no_token"))
	}
	if c.account != "" && !accountID.MatchString(c.account) { // it becomes part of the API path
		return nil, errors.New(msg.T("cloudflare.bad_account"))
	}
	if c.base == "" {
		c.base = defaultBase
	}
	return c, nil
}

type envelope struct {
	Success bool `json:"success"`
	Errors  []struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"errors"`
	Result     json.RawMessage `json:"result"`
	ResultInfo struct {
		TotalPages int `json:"total_pages"`
	} `json:"result_info"`
}

// apiError is a failed API call. status is the HTTP status, or 0 if no response came.
type apiError struct {
	status int
	text   string
}

func (e *apiError) Error() string { return e.text }

// noOrganization reports whether err is the answer to reading the Zero Trust organization of an account
// that has none. The API documents no code for it, so it is any 4XX but those of a bad token or a rate limit.
func noOrganization(err error) bool {
	var e *apiError
	return errors.As(err, &e) && e.status >= 400 && e.status < 500 && e.status != 401 && e.status != 403 && e.status != 429
}

// do sends one request and decodes "result" into result (if not nil). It returns the total pages of a list.
// Errors name the method and the path without the query; they never contain the API token.
func (c *Client) do(method, path string, body, result any) (int, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}
		rd = bytes.NewReader(b)
	}
	where := method + " " + strings.SplitN(path, "?", 2)[0]
	status := 0 // no response yet
	fail := func(s string) error { return &apiError{status, msg.T("cloudflare.api_error", where+": "+s)} }
	req, err := http.NewRequest(method, c.base+path, rd)
	if err != nil {
		return 0, fail(err.Error())
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("User-Agent", c.ua)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, fail(err.Error())
	}
	defer resp.Body.Close()
	status = resp.StatusCode
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return 0, fail(err.Error())
	}
	var env envelope
	if err := json.Unmarshal(data, &env); err != nil {
		return 0, fail(resp.Status)
	}
	if !env.Success {
		var s []string
		for _, e := range env.Errors {
			s = append(s, fmt.Sprintf("%d %s", e.Code, e.Message))
		}
		if len(s) == 0 {
			s = append(s, resp.Status)
		}
		return 0, fail(strings.Join(s, "; "))
	}
	if result != nil && len(env.Result) > 0 {
		if err := json.Unmarshal(env.Result, result); err != nil {
			return 0, fail(err.Error())
		}
	}
	return env.ResultInfo.TotalPages, nil
}

// list gets every page of a list endpoint.
func list[T any](c *Client, path string, q url.Values) ([]T, error) {
	var all []T
	for page := 1; ; page++ {
		q.Set("page", strconv.Itoa(page))
		var part []T
		pages, err := c.do("GET", path+"?"+q.Encode(), nil, &part)
		if err != nil {
			return nil, err
		}
		all = append(all, part...)
		if page >= pages || len(part) == 0 {
			return all, nil
		}
	}
}

type zone struct {
	ID      string `json:"id"`
	Account struct {
		ID string `json:"id"`
	} `json:"account"`
}

type tunnel struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"` // inactive, degraded, healthy or down
}

type record struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	Content string `json:"content"`
}

type idp struct {
	ID   string `json:"id"`
	Type string `json:"type"`
}

type rule struct {
	Email *struct {
		Email string `json:"email"`
	} `json:"email,omitempty"`
}

type policy struct {
	ID       string            `json:"id"`
	Name     string            `json:"name"`
	Decision string            `json:"decision"`
	Include  []rule            `json:"include"`
	Exclude  []json.RawMessage `json:"exclude"`
	Require  []json.RawMessage `json:"require"`
}

// only reports whether the policy allows exactly the email rules and nothing else
// (no other kind of rule such as everyone, no exclude or require, decision allow).
func (p *policy) only(emails []string) bool {
	return p.Decision == "allow" && len(p.Exclude) == 0 && len(p.Require) == 0 && len(p.Include) == len(emails)
}

type app struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Domain   string `json:"domain"`
	Aud      string `json:"aud"`
	Policies []struct {
		ID string `json:"id"`
	} `json:"policies"`
}

// only reports whether the application is askpw's and uses policy p alone.
func (a *app) only(name string, p *policy) bool {
	return a.Name == name && p != nil && len(a.Policies) == 1 && a.Policies[0].ID == p.ID
}

// emails returns the addresses of the policy's email rules.
func (p *policy) emails() []string {
	var s []string
	for _, r := range p.Include {
		if r.Email != nil {
			s = append(s, r.Email.Email)
		}
	}
	return s
}

func rules(emails []string) []rule {
	r := make([]rule, len(emails))
	for i, e := range emails {
		r[i].Email = &struct {
			Email string `json:"email"`
		}{e}
	}
	return r
}
