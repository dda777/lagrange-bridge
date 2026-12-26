// Package auth links the bridge to a pilot's account on the site with the
// OAuth 2.0 Device Authorization Grant (RFC 8628) and keeps the tokens.
package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"runtime"
	"strings"
	"time"

	"github.com/dda777/lagrange-bridge/internal/site"
)

const (
	tokenPath   = "/bridge/oauth/token"
	deviceGrant = "urn:ietf:params:oauth:grant-type:device_code"

	defaultInterval = 5 * time.Second
	backOffStep     = 5 * time.Second
	maxInterval     = time.Minute
)

var (
	ErrDenied      = errors.New("the request was rejected on the site (this also happens when 3 programs are already linked)")
	ErrCodeExpired = errors.New("the code expired, run link again")
)

// Replaced by tests.
var (
	now   = time.Now
	sleep = func(ctx context.Context, d time.Duration) error {
		timer := time.NewTimer(d)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return nil
		}
	}
)

// requestTokens calls the token endpoint. The new access token is counted from
// the moment the request was sent.
func requestTokens(ctx context.Context, c *site.Client, request map[string]string) (Tokens, error) {
	var reply struct {
		Access    string `json:"access_token"`
		Refresh   string `json:"refresh_token"`
		ExpiresIn int    `json:"expires_in"`
		Scope     string `json:"scope"`
	}
	sent := now()
	if err := c.Do(ctx, http.MethodPost, tokenPath, "", request, &reply); err != nil {
		return Tokens{}, err
	}
	if reply.Access == "" || reply.Refresh == "" || reply.ExpiresIn <= 0 {
		return Tokens{}, errors.New("the site's reply has no tokens")
	}
	return Tokens{
		Access:        reply.Access,
		Refresh:       reply.Refresh,
		AccessExpires: sent.Add(time.Duration(reply.ExpiresIn) * time.Second),
		Scope:         strings.Fields(reply.Scope),
	}, nil
}

func errorCode(err error) (status int, code string) {
	var api *site.APIError
	if errors.As(err, &api) {
		return api.Status, api.Code
	}
	return 0, ""
}

// Link asks the site for a code, hands it to show and waits until the pilot
// decides on the site. The caller saves the tokens.
func Link(ctx context.Context, c *site.Client, name string, scope []string, show func(userCode, uri string)) (Tokens, error) {
	var start struct {
		DeviceCode  string `json:"device_code"`
		UserCode    string `json:"user_code"`
		URI         string `json:"verification_uri"`
		URIComplete string `json:"verification_uri_complete"`
		ExpiresIn   int    `json:"expires_in"`
		Interval    int    `json:"interval"`
	}
	request := map[string]string{"name": name, "platform": runtime.GOOS + "/" + runtime.GOARCH, "scope": strings.Join(scope, " ")}
	started := now()
	if err := c.Do(ctx, http.MethodPost, "/bridge/oauth/device", "", request, &start); err != nil {
		return Tokens{}, fmt.Errorf("asking for a code: %w", err)
	}
	if start.DeviceCode == "" || start.UserCode == "" || start.ExpiresIn <= 0 {
		return Tokens{}, errors.New("the site's reply has no code")
	}
	uri := start.URIComplete
	if uri == "" {
		uri = start.URI
	}
	show(start.UserCode, uri)

	interval := time.Duration(start.Interval) * time.Second
	if interval <= 0 {
		interval = defaultInterval
	}
	deadline := started.Add(time.Duration(start.ExpiresIn) * time.Second)
	poll := map[string]string{"grant_type": deviceGrant, "device_code": start.DeviceCode}
	for {
		if err := sleep(ctx, min(interval, deadline.Sub(now()))); err != nil {
			return Tokens{}, err
		}
		if !now().Before(deadline) {
			return Tokens{}, ErrCodeExpired
		}
		tokens, err := requestTokens(ctx, c, poll)
		if err == nil {
			return tokens, nil
		}
		if ctx.Err() != nil {
			return Tokens{}, ctx.Err()
		}
		switch status, code := errorCode(err); {
		case code == "authorization_pending":
		case code == "slow_down" || status == http.StatusTooManyRequests:
			interval = max(interval, min(interval+backOffStep, maxInterval))
		case code == "access_denied":
			return Tokens{}, ErrDenied
		case code == "expired_token":
			return Tokens{}, ErrCodeExpired
		case site.Retryable(err):
		default:
			return Tokens{}, err
		}
	}
}
