// Package site talks to the lagrange.social API.
package site

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync/atomic"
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
	ErrRedirect = errors.New("the site redirected to another address, refused")
)

// NetworkError is an ErrNetwork with its cause.
type NetworkError struct {
	Host string
	Err  error
}

func (e *NetworkError) Error() string {
	return fmt.Sprintf("cannot reach %s: %s", e.Host, shortCause(e.Err))
}

func (e *NetworkError) Unwrap() error { return e.Err }

func (e *NetworkError) Is(target error) bool { return target == ErrNetwork }

func shortCause(err error) string {
	var (
		request *url.Error
		dns     *net.DNSError
		op      *net.OpError
		timeout net.Error
	)
	if errors.As(err, &request) {
		err = request.Err
	}
	switch {
	case errors.As(err, &dns):
		return "the name was not found"
	case errors.As(err, &timeout) && timeout.Timeout():
		return "timed out"
	case errors.As(err, &op):
		return op.Err.Error()
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "the connection was closed"
	}
	return err.Error()
}

// APIError is a reply with a status other than 2xx. Code and Message are empty
// if the body was not the usual JSON error. They come from the server: do not
// print them as they are.
type APIError struct {
	Status  int
	Code    string
	Message string
}

var printableCode = regexp.MustCompile(`^[a-z_]{1,40}$`)

func (e *APIError) Error() string {
	if !printableCode.MatchString(e.Code) {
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
	// Version goes into the User-Agent; empty means the built-in one.
	Version string
	// HTTP replaces the default client, which has a timeout and never follows a
	// redirect to another host.
	HTTP *http.Client
	// StreamHTTP replaces the client of Stream, which has no overall timeout.
	StreamHTTP *http.Client

	// noGzip is set once the site refused a compressed body.
	noGzip atomic.Bool
	// lastEvent is the id of the latest event that had one. It lives only as
	// long as the program: a new one must not have a call sent again that the
	// old one may have executed.
	lastEvent atomic.Value
}

// New returns a client for base, or for DefaultBase if base is empty.
func New(base string) (*Client, error) {
	if base == "" {
		base = DefaultBase
	}
	if err := checkBase(base); err != nil {
		return nil, err
	}
	return &Client{Base: normalize(base), HTTP: defaultHTTP()}, nil
}

// FromEnv returns the client of the program: for LAGRANGE_API if it is set,
// for DefaultBase otherwise. version goes into the User-Agent.
func FromEnv(version string) (*Client, error) {
	c, err := New(os.Getenv("LAGRANGE_API"))
	if err != nil {
		return nil, err
	}
	c.Version = version
	return c, nil
}

// Issuer is the base address in one spelling. Tokens are bound to it.
func (c *Client) Issuer() string { return normalize(c.Base) }

func normalize(base string) string {
	u, err := url.Parse(base)
	if err != nil {
		return base
	}
	u.Host = strings.ToLower(u.Host)
	if port := u.Port(); u.Scheme == "https" && port == "443" || u.Scheme == "http" && port == "80" {
		u.Host = strings.TrimSuffix(u.Host, ":"+port)
	}
	u.Path, u.RawPath = strings.TrimRight(u.Path, "/"), ""
	return u.String()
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
	var body []byte
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = data
	}
	return c.send(ctx, method, path, token, body, "", out)
}

// send is Do with a body that is already encoded as its Content-Encoding says.
func (c *Client) send(ctx context.Context, method, path, token string, body []byte, encoding string, out any) error {
	req, err := c.newRequest(ctx, method, path, token, body)
	if err != nil {
		return err
	}
	if encoding != "" {
		req.Header.Set("Content-Encoding", encoding)
	}
	client := c.HTTP
	if client == nil {
		client = defaultHTTP()
	}
	res, err := client.Do(req)
	if errors.Is(err, ErrRedirect) {
		return ErrRedirect
	}
	if err != nil {
		return &NetworkError{Host: req.URL.Host, Err: err}
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, maxBody+1))
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return apiError(res.StatusCode, data)
	}
	if err != nil {
		return &NetworkError{Host: req.URL.Host, Err: err}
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

// newRequest builds a request to the API; body is JSON or nil.
func (c *Client) newRequest(ctx context.Context, method, path, token string, body []byte) (*http.Request, error) {
	if err := checkBase(c.Base); err != nil {
		return nil, err
	}
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Base+path, reader)
	if err != nil {
		return nil, err
	}
	agent := c.Version
	if agent == "" {
		agent = version.Version
	}
	req.Header.Set("User-Agent", "lagrange-bridge/"+agent)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return req, nil
}

func apiError(status int, body []byte) *APIError {
	var reply struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &reply) != nil {
		reply.Error, reply.Message = "", ""
	}
	return &APIError{Status: status, Code: reply.Error, Message: reply.Message}
}
