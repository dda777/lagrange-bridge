package site

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"
)

func fakeSite(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	c, err := New(s.URL)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestPostStateSendsTheSnapshot(t *testing.T) {
	var body map[string]any
	c := fakeSite(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/bridge/state" || r.Header.Get("Authorization") != "Bearer lgo_x" {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		json.NewDecoder(r.Body).Decode(&body)
		io.WriteString(w, `{"ok":true,"pollMs":15000}`)
	})
	reply, err := c.PostState(context.Background(), "lgo_x", Snapshot{V: 1, At: 5, Bridge: Bridge{Version: "1", Platform: "linux/amd64", Engine: "none"}, Game: "closed", Events: []Event{}})
	if err != nil || reply != (Reply{PollMs: 15000}) {
		t.Fatalf("%+v %v", reply, err)
	}
	want := map[string]any{
		"v": 1.0, "at": 5.0, "game": "closed", "ship": nil, "industry": nil, "industryAt": nil, "cargo": nil, "cargoAt": nil, "events": []any{},
		"bridge": map[string]any{"version": "1", "platform": "linux/amd64", "engine": "none"},
	}
	if !reflect.DeepEqual(body, want) {
		t.Errorf("%v", body)
	}
}

func TestPostStateReadsNeedCargo(t *testing.T) {
	var body map[string]any
	c := fakeSite(t, func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&body)
		io.WriteString(w, `{"ok":true,"pollMs":15000,"needCargo":true}`)
	})
	at := int64(9)
	reply, err := c.PostState(context.Background(), "t", Snapshot{CargoSame: true, CargoAt: &at})
	if err != nil || !reply.NeedCargo || reply.PollMs != 15000 {
		t.Fatalf("%+v %v", reply, err)
	}
	if cargo, sent := body["cargo"]; !sent || cargo != nil || body["cargoSame"] != true || body["cargoAt"] != 9.0 {
		t.Errorf("%v", body)
	}
}

func TestPostStateTooLarge(t *testing.T) {
	c := fakeSite(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(413)
		io.WriteString(w, `{"error":"too_large"}`)
	})
	_, err := c.PostState(context.Background(), "t", Snapshot{})
	var api *APIError
	if !errors.Is(err, ErrTooLarge) || !errors.As(err, &api) || api.Status != 413 {
		t.Errorf("%v", err)
	}
}

func TestStreamReadsEventsAndPings(t *testing.T) {
	c := fakeSite(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/bridge/stream" || r.Header.Get("Authorization") != "Bearer lgo_x" {
			t.Errorf("%s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "event: hello\ndata: {\"pollMs\":15000}\n\n: ping\n\nevent: poll\r\nid: 4\r\ndata: {}\r\n\r\ndata: a\ndata: b\n\nevent: cut\ndata: {}")
	})
	var got []ServerEvent
	if err := c.Stream(context.Background(), "lgo_x", func(e ServerEvent) { got = append(got, e) }); err != nil {
		t.Fatal(err)
	}
	want := []ServerEvent{
		{Name: "hello", Data: json.RawMessage(`{"pollMs":15000}`)},
		{Name: Ping},
		{Name: "poll", ID: "4", Data: json.RawMessage(`{}`)},
		{Name: "message", Data: json.RawMessage("a\nb")},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%+v", got)
	}
}

func TestStreamRefusals(t *testing.T) {
	c := fakeSite(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(429)
		io.WriteString(w, `{"error":"rate_limited"}`)
	})
	err := c.Stream(context.Background(), "t", func(ServerEvent) { t.Error("event") })
	var api *APIError
	if !errors.As(err, &api) || api.Status != 429 {
		t.Errorf("%v", err)
	}
	other := fakeSite(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://localhost:1/elsewhere", http.StatusFound)
	})
	if err := other.Stream(context.Background(), "t", func(ServerEvent) {}); !errors.Is(err, ErrRedirect) {
		t.Errorf("%v", err)
	}
	plain := &Client{Base: "http://example.invalid"}
	if err := plain.Stream(context.Background(), "t", func(ServerEvent) {}); err == nil {
		t.Error("plain HTTP accepted")
	}
}

func TestStreamHasNoOverallTimeout(t *testing.T) {
	c := &Client{}
	client := c.streamHTTP()
	tr, ok := client.Transport.(*http.Transport)
	if client.Timeout != 0 || !ok || tr.ResponseHeaderTimeout <= 0 || tr.TLSHandshakeTimeout <= 0 || client.CheckRedirect == nil {
		t.Errorf("%+v", client)
	}
}

func TestStreamEndsWithTheContext(t *testing.T) {
	c := fakeSite(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, ": ping\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := c.Stream(ctx, "t", func(ServerEvent) { cancel() }); !errors.Is(err, context.Canceled) {
		t.Errorf("%v", err)
	}
}
