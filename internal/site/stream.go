package site

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"regexp"
	"strings"
	"time"
)

const (
	dialTimeout   = 10 * time.Second
	headerTimeout = 30 * time.Second
	maxLine       = 64 << 10
	maxEventData  = 1 << 20
)

// Ping is the Name of the event Stream makes of a comment line, which the site
// sends to show that the connection is alive.
const Ping = ":ping"

// printableID is the form of the ids that go back to the site in a header.
var printableID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// ServerEvent is one server-sent event.
type ServerEvent struct {
	Name string
	ID   string
	Data json.RawMessage
}

// streamHTTP is like the default client but has no limit on the whole request:
// only on getting connected and answered.
func (c *Client) streamHTTP() *http.Client {
	if c.StreamHTTP != nil {
		return c.StreamHTTP
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = (&net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second}).DialContext
	transport.TLSHandshakeTimeout = dialTimeout
	transport.ResponseHeaderTimeout = headerTimeout
	// Each stream is one connection that is closed with it.
	transport.DisableKeepAlives = true
	client := defaultHTTP()
	client.Timeout, client.Transport = 0, transport
	return client
}

// Stream opens GET /bridge/stream and calls on for each event and comment until
// the connection ends. A later one tells the site the id of the last event, so
// that a call lost with the connection comes again. A clean end returns nil. It does not watch for silence:
// the caller cancels ctx.
func (c *Client) Stream(ctx context.Context, token string, on func(ServerEvent)) error {
	req, err := c.newRequest(ctx, http.MethodGet, "/bridge/stream", token, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/event-stream")
	if id, _ := c.lastEvent.Load().(string); id != "" {
		req.Header.Set("Last-Event-ID", id)
	}
	res, err := c.streamHTTP().Do(req)
	if errors.Is(err, ErrRedirect) {
		return ErrRedirect
	}
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return &NetworkError{Host: req.URL.Host, Err: err}
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		data, _ := io.ReadAll(io.LimitReader(res.Body, maxLine))
		return apiError(res.StatusCode, data)
	}

	var (
		event ServerEvent
		data  []string
		size  int
	)
	lines := bufio.NewScanner(res.Body)
	lines.Buffer(nil, maxLine)
	for lines.Scan() {
		line := lines.Text()
		field, value, _ := strings.Cut(line, ":")
		value = strings.TrimPrefix(value, " ")
		switch {
		case line == "":
			if event.Name != "" || data != nil {
				if event.Name == "" {
					event.Name = "message"
				}
				if data != nil {
					event.Data = json.RawMessage(strings.Join(data, "\n"))
				}
				on(event)
				if printableID.MatchString(event.ID) {
					c.lastEvent.Store(event.ID)
				}
			}
			event, data, size = ServerEvent{}, nil, 0
		case field == "":
			on(ServerEvent{Name: Ping})
		case field == "event":
			event.Name = value
		case field == "id":
			event.ID = value
		case field == "data":
			if size += len(value) + 1; size > maxEventData {
				return errors.New("the site's event is too large")
			}
			data = append(data, value)
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err := lines.Err(); err != nil {
		return &NetworkError{Host: req.URL.Host, Err: err}
	}
	return nil
}
