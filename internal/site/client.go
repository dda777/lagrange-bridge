// Package site talks to the lagrange.social API.
package site

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/dda777/lagrange-bridge/internal/version"
)

// DefaultBase is the API of the public site.
const DefaultBase = "https://lagrange.social/api"

const (
	timeout      = 30 * time.Second
	maxBody      = 1 << 20
	maxRedirects = 10
)

var (
	// ErrNetwork means no complete reply arrived, so it is unknown whether the
	// site handled the request.
	ErrNetwork = errors.New("cannot reach the site")
	// ErrRedirect means the site redirected to another host or scheme.
	ErrRedirect = errors.New("refused a redirect to another address")
)

// APIError is a reply with a status other than 2xx. Code and Message are empty
// if the body was not the usual JSON error.
type APIError struct {
	Status  int
	Code    string
	Message string
}

func (e *APIError) Error() string {
	if e.Code == "" {
		return fmt.Sprintf("the site answered %d", e.Status)
	}
	return fmt.Sprintf("the site answered %d %s", e.Status, e.Code)
}

// Retryable reports whether the same request may succeed later.
func Retryable(err error) bool {
	var api *APIError
	if errors.As(err, &api) {
		return api.Status == http.StatusTooManyRequests || api.Status >= 500
	}
	return errors.Is(err, ErrNetwork)
}

// Client sends JSON requests to the API.
type Client struct {
	Base string
	// HTTP replaces the default client, which has a timeout and never follows a
	// redirect to another host.
	HTTP *http.Client
}

// New returns a client for base, or for DefaultBase if base is empty.
func New(base string) (*Client, error) {
	if base == "" {
		base = DefaultBase
	}
	if err := checkBase(base); err != nil {
		return nil, err
	}
	return &Client{Base: base, HTTP: defaultHTTP()}, nil
}

// checkBase keeps tokens from travelling in clear text.
func checkBase(base string) error {
	u, err := url.Parse(base)
	if err == nil && u.Host != "" {
		local := u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1"
		if u.Scheme == "https" || u.Scheme == "http" && local {
			return nil
		}
	}
	return fmt.Errorf("the site address %q must use HTTPS (plain HTTP is allowed for localhost only)", base)
}

func defaultHTTP() *http.Client {
	return &http.Client{
		Timeout: timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			first := via[0].URL
			if req.URL.Host != first.Host || req.URL.Scheme != first.Scheme || len(via) >= maxRedirects {
				return ErrRedirect
			}
			return nil
		},
	}
}

// Do sends in as JSON and decodes a 2xx reply into out. token, in and out may
// be empty. A reply over 1 MiB is an error.
func (c *Client) Do(ctx context.Context, method, path, token string, in, out any) error {
	if err := checkBase(c.Base); err != nil {
		return err
	}
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Base+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "lagrange-bridge/"+version.Version)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	client := c.HTTP
	if client == nil {
		client = defaultHTTP()
	}
	res, err := client.Do(req)
	if errors.Is(err, ErrRedirect) {
		return err
	}
	if err != nil {
		return fmt.Errorf("%w: %w", ErrNetwork, err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, maxBody+1))
	if res.StatusCode < 200 || res.StatusCode > 299 {
		var reply struct {
			Error   string `json:"error"`
			Message string `json:"message"`
		}
		if json.Unmarshal(data, &reply) != nil {
			reply.Error, reply.Message = "", ""
		}
		return &APIError{Status: res.StatusCode, Code: reply.Error, Message: reply.Message}
	}
	if err != nil {
		return fmt.Errorf("%w: %w", ErrNetwork, err)
	}
	if len(data) > maxBody {
		return errors.New("the site's reply is too large")
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return errors.New("the site's reply is not the expected JSON")
	}
	return nil
}
