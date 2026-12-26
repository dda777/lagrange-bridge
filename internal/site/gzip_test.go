package site

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math/rand/v2"
	"net/http"
	"reflect"
	"testing"
)

// received is a request body as it came over the wire and unpacked.
type received struct {
	encoding   string
	wire, body []byte
}

func receive(t *testing.T, r *http.Request) received {
	t.Helper()
	wire, err := io.ReadAll(r.Body)
	if err != nil {
		t.Error(err)
	}
	got := received{encoding: r.Header.Get("Content-Encoding"), wire: wire, body: wire}
	if got.encoding == "gzip" {
		z, err := gzip.NewReader(bytes.NewReader(wire))
		if err != nil {
			t.Error(err)
			return got
		}
		if got.body, err = io.ReadAll(z); err != nil {
			t.Error(err)
		}
	}
	return got
}

// sized is a snapshot whose JSON has exactly n bytes.
func sized(t *testing.T, n int) Snapshot {
	t.Helper()
	s := Snapshot{V: 1, Events: []Event{}}
	empty, _ := json.Marshal(s)
	s.Bridge.Version = string(bytes.Repeat([]byte("a"), n-len(empty)))
	if data, _ := json.Marshal(s); len(data) != n {
		t.Fatalf("%d bytes", len(data))
	}
	return s
}

// noise is a snapshot of about n bytes that gzip cannot make much smaller.
func noise(n int) Snapshot {
	r := rand.New(rand.NewPCG(1, 2))
	text := make([]byte, n)
	for i := range text {
		text[i] = byte('0' + r.IntN(64))
	}
	data, _ := json.Marshal(string(text))
	return Snapshot{Industry: data, Events: []Event{}}
}

func TestPostStateCompressesLargeBodies(t *testing.T) {
	var got received
	c := fakeSite(t, func(w http.ResponseWriter, r *http.Request) {
		got = receive(t, r)
		if r.Header.Get("Content-Type") != "application/json" {
			t.Error("Content-Type", r.Header.Get("Content-Type"))
		}
		io.WriteString(w, `{"ok":true,"pollMs":15000}`)
	})
	for n, encoding := range map[int]string{500: "", 1024: "", 1025: "gzip", 20_000: "gzip"} {
		s := sized(t, n)
		if _, err := c.PostState(context.Background(), "t", s); err != nil {
			t.Fatal(err)
		}
		want, _ := json.Marshal(s)
		if got.encoding != encoding || !reflect.DeepEqual(got.body, want) {
			t.Errorf("%d bytes: encoding %q, %d bytes arrived", n, got.encoding, len(got.body))
		}
		if size := c.WireSize(s); size != len(got.wire) {
			t.Errorf("%d bytes: WireSize %d, sent %d", n, size, len(got.wire))
		}
	}
}

func TestPostStateStopsCompressingAfter415(t *testing.T) {
	var got []received
	c := fakeSite(t, func(w http.ResponseWriter, r *http.Request) {
		got = append(got, receive(t, r))
		if got[len(got)-1].encoding != "" {
			w.WriteHeader(415)
			return
		}
		io.WriteString(w, `{"ok":true,"pollMs":30000,"needCargo":true}`)
	})
	s := sized(t, 5000)
	reply, err := c.PostState(context.Background(), "t", s)
	if err != nil || reply != (Reply{PollMs: 30000, NeedCargo: true, GzipRefused: true}) {
		t.Fatalf("%+v %v", reply, err)
	}
	if len(got) != 2 || got[0].encoding != "gzip" || got[1].encoding != "" || !bytes.Equal(got[0].body, got[1].body) {
		t.Fatalf("%d requests", len(got))
	}
	reply, err = c.PostState(context.Background(), "t", s)
	if err != nil || reply.GzipRefused || len(got) != 3 || got[2].encoding != "" || c.WireSize(s) != 5000 {
		t.Errorf("%+v %v, %d requests", reply, err, len(got))
	}
}

func TestPostState415WithoutCompressionIsNotRepeated(t *testing.T) {
	requests := 0
	c := fakeSite(t, func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.WriteHeader(415)
	})
	reply, err := c.PostState(context.Background(), "t", sized(t, 500))
	var api *APIError
	if !errors.As(err, &api) || api.Status != 415 || requests != 1 || reply.GzipRefused {
		t.Errorf("%+v %v, %d requests", reply, err, requests)
	}
}

func TestPostStateDoesNotResendMoreThanTheWireLimit(t *testing.T) {
	requests := 0
	c := fakeSite(t, func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.WriteHeader(415)
	})
	reply, err := c.PostState(context.Background(), "t", sized(t, MaxWire+1))
	if !errors.Is(err, ErrTooLarge) || requests != 1 || !reply.GzipRefused {
		t.Errorf("%+v %v, %d requests", reply, err, requests)
	}
	if size := c.WireSize(noise(400_000)); size <= MaxWire {
		t.Errorf("WireSize %d", size)
	}
}
