package fleet

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/dda777/lagrange-bridge/internal/site"
	"github.com/dda777/lagrange-bridge/internal/version"
)

const (
	// MinSecret is the shortest secret the api accepts.
	MinSecret = 32

	// The api closes a connection that was idle for 5 s. One that is given up
	// sooner here is never written to at the moment it is closed there, which
	// would make a call without an outcome out of nothing.
	idleConn = 3 * time.Second

	listTimeout      = 10 * time.Second
	planTimeout      = 30 * time.Second
	decisionsTimeout = 10 * time.Second

	maxReply = 4 << 20
)

// Client speaks to the routes /bridge/engine/* of the api.
type Client struct {
	base, secret string
	http         *http.Client
	// CallTimeout replaces the time one call may take in tests.
	CallTimeout time.Duration
}

// NewClient takes the address of the api inside the compose network. The secret
// is not to leave it, so a public address is refused.
func NewClient(base, secret string) (*Client, error) {
	switch {
	case secret == "":
		return nil, errors.New("the secret is not set")
	case len(secret) < MinSecret:
		return nil, fmt.Errorf("the secret is shorter than %d characters", MinSecret)
	case strings.ContainsFunc(secret, func(r rune) bool { return r <= ' ' || r > '~' }):
		return nil, errors.New("the secret has characters a header cannot carry")
	}
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "http" || !inside(u.Hostname()) || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("the address of the api must be plain HTTP to a host of the compose network, like http://api:8788")
	}
	return &Client{
		base: strings.TrimRight(base, "/"), secret: secret, CallTimeout: callTimeout,
		http: &http.Client{
			// No proxy, whatever the environment says: the api refuses a request that
			// came through one, and the proxy would learn the secret.
			Transport: &http.Transport{
				DialContext:         (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
				MaxIdleConnsPerHost: 64,
				IdleConnTimeout:     idleConn,
				DisableCompression:  true,
			},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

// inside tells whether the host is a name of the compose network or a private
// address.
func inside(host string) bool {
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback() || ip.IsPrivate()
	}
	return host != "" && !strings.Contains(host, ".")
}

// apiError is a refusal of the api. It unwraps to a site.APIError.
type apiError struct {
	site.APIError
	// Until and SettleAt are times of the api: no action before either.
	Until, SettleAt time.Time
	// HoldStarts, if set, says that only starts are refused, and for how long.
	HoldStarts time.Duration
}

func (e *apiError) Error() string { return "the api: " + e.APIError.Error() }
func (e *apiError) Unwrap() error { return &e.APIError }

// lostError means no usable reply arrived.
type lostError struct {
	// unsent: the request never got a connection, so the api has not seen it.
	unsent bool
	err    error
}

func (e *lostError) Error() string {
	if e.unsent {
		return "the api cannot be reached: " + e.err.Error()
	}
	return "no usable reply of the api: " + e.err.Error()
}
func (e *lostError) Unwrap() error { return e.err }

var (
	errTooLarge = errors.New("it is too large")
	errShape    = errors.New("it is not the expected JSON")
)

// send makes one request, never a second one.
func (c *Client) send(ctx context.Context, timeout time.Duration, method, path string, in, out any) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	// A POST is sent again by net/http only if nothing of it was written.
	var connected atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { connected.Store(true) }})
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return &lostError{unsent: true, err: errShape}
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+"/bridge/engine"+path, body)
	if err != nil {
		return &lostError{unsent: true, err: err}
	}
	req.Header.Set("X-Engine-Secret", c.secret)
	req.Header.Set("User-Agent", "lagrange-engine/"+version.Version)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.http.Do(req)
	if err != nil {
		// Without the method and the address, which say nothing new.
		var u *url.Error
		if errors.As(err, &u) {
			err = u.Err
		}
		return &lostError{unsent: !connected.Load(), err: err}
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, maxReply+1))
	switch {
	case res.StatusCode != http.StatusOK:
		return refusal(res.StatusCode, data)
	case err != nil:
		return &lostError{err: err}
	case len(data) > maxReply:
		return &lostError{err: errTooLarge}
	case json.Unmarshal(data, out) != nil:
		return &lostError{err: errShape}
	}
	return nil
}

func refusal(status int, data []byte) error {
	var reply struct {
		Error    string  `json:"error"`
		Until    float64 `json:"until"`
		SettleAt float64 `json:"settleAt"`
		HoldMs   float64 `json:"holdStartsMs"`
	}
	if json.Unmarshal(data, &reply) != nil {
		reply.Error = ""
	}
	hold := site.HoldFor(int64(min(reply.HoldMs, 1e12)))
	return &apiError{APIError: site.APIError{Status: status, Code: reply.Error}, Until: millis(reply.Until), SettleAt: millis(reply.SettleAt), HoldStarts: hold}
}

func millis(ms float64) time.Time {
	if ms <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(int64(ms))
}

// Account is one pilot whose production the engine is to run.
type Account struct {
	ID string `json:"accountId"`
	site.Production
}

// Accounts lists the pilots who chose the engine on the site, whose bridge is
// connected and may produce. The question says that this engine understands steps that
// refine: the site shows it before the first plan. Rows that cannot be read are left out and counted.
func (c *Client) Accounts(ctx context.Context) (accounts []Account, unread int, err error) {
	var reply struct {
		Accounts []json.RawMessage `json:"accounts"`
	}
	if err := c.send(ctx, listTimeout, http.MethodGet, "/accounts?refine=1", nil, &reply); err != nil {
		return nil, 0, err
	}
	if reply.Accounts == nil {
		return nil, 0, &lostError{err: errShape}
	}
	for _, row := range reply.Accounts {
		var a Account
		if site.ParseProduction(row, &a, &a.Production) != nil || a.ID == "" {
			unread++
			continue
		}
		a.Mode = site.ModeServer // The list holds no others.
		accounts = append(accounts, a)
	}
	return accounts, unread, nil
}

// callReply is what became of a call that got to the bridge.
type callReply struct {
	Kind     string          `json:"kind"`
	Reason   string          `json:"reason"`
	Reply    json.RawMessage `json:"reply"`
	SettleAt float64         `json:"settleAt"`
}

func (c *Client) call(ctx context.Context, account, command string, args map[string]json.RawMessage) (reply callReply, err error) {
	if args == nil {
		args = map[string]json.RawMessage{}
	}
	err = c.send(ctx, c.CallTimeout, http.MethodPost, "/call", map[string]any{"accountId": account, "command": command, "arguments": args}, &reply)
	return reply, err
}

// plan also gives for how long no job may be started from now.
func (c *Client) plan(ctx context.Context, account string, cargo, industry json.RawMessage) (plan json.RawMessage, hold time.Duration, err error) {
	err = c.send(ctx, planTimeout, http.MethodPost, "/plan", map[string]any{"accountId": account, "cargo": cargo, "industry": industry, "refine": true}, &plan)
	if err != nil {
		return nil, 0, err
	}
	var says struct {
		HoldMs *int64 `json:"holdStartsMs"`
	}
	if json.Unmarshal(plan, &says) != nil || says.HoldMs == nil || *says.HoldMs < 0 {
		return nil, 0, &lostError{err: errShape}
	}
	return plan, site.HoldFor(*says.HoldMs), nil
}

func (c *Client) decisions(ctx context.Context, account string, decisions []site.Decision) (skipped int, err error) {
	var reply site.DecisionsReply
	err = c.send(ctx, decisionsTimeout, http.MethodPost, "/decisions", map[string]any{"accountId": account, "decisions": decisions}, &reply)
	return reply.Skipped, err
}
