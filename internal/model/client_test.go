package model

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kmesiab/go-incident-harness/internal/contract"
)

func TestRetryBackoff(t *testing.T) {
	ok := `{"choices":[{"finish_reason":"stop","message":{"content":"done"}}],"usage":{"total_tokens":3,"cost":0}}`
	for _, tc := range []struct {
		name string
		code int
		body string
	}{
		{"429", http.StatusTooManyRequests, ""},
		{"408", http.StatusRequestTimeout, ""},
		{"body", http.StatusOK, `{"error":{"code":429,"message":"rate limit"}}`},
		{"choice", http.StatusOK, `{"choices":[{"finish_reason":"error","error":{"code":502,"message":"down"}}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var n atomic.Int32
			var first, second atomic.Int64
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if n.Add(1) == 1 {
					first.Store(time.Now().UnixNano())
					if tc.body != "" {
						fmt.Fprint(w, tc.body)
						return
					}
					w.WriteHeader(tc.code)
					return
				}
				second.Store(time.Now().UnixNano())
				fmt.Fprint(w, ok)
			}))
			defer srv.Close()
			client, err := New(Config{Endpoint: srv.URL + "/v1/chat/completions", Model: "m", APIKey: "k", AllowLoopbackHTTP: true})
			if err != nil {
				t.Fatal(err)
			}
			d, err := client.Decide(t.Context(), contract.Input{})
			waited := time.Duration(second.Load() - first.Load())
			if err != nil || n.Load() != 2 || d.Report != "done" || d.Tokens != 3 || d.Cost != "0" || d.Unmetered != 1 || waited < time.Second-50*time.Millisecond {
				t.Fatalf("%s %+v %v calls=%d waited=%s", tc.name, d, err, n.Load(), waited)
			}
		})
	}
}

func TestRetryTransport(t *testing.T) {
	ok := `{"choices":[{"finish_reason":"stop","message":{"content":"done"}}],"usage":{"total_tokens":3,"cost":0}}`
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) == 1 {
			hj, ok := w.(http.Hijacker)
			if !ok {
				t.Error("hijack")
				return
			}
			conn, _, err := hj.Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			conn.Close()
			return
		}
		fmt.Fprint(w, ok)
	}))
	defer srv.Close()
	client, err := New(Config{Endpoint: srv.URL + "/v1/chat/completions", Model: "m", APIKey: "k", AllowLoopbackHTTP: true})
	if err != nil {
		t.Fatal(err)
	}
	d, err := client.Decide(t.Context(), contract.Input{})
	if err != nil || n.Load() != 2 || d.Report != "done" {
		t.Fatalf("%+v %v calls=%d", d, err, n.Load())
	}
}

func TestTransportErrorKeepsCause(t *testing.T) {
	client, err := New(Config{Endpoint: "http://127.0.0.1:1/v1/chat/completions", Model: "m", APIKey: "k", AllowLoopbackHTTP: true})
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Decide(t.Context(), contract.Input{RequireUsage: true})
	if err == nil || !strings.Contains(err.Error(), "model request failed:") || err.Error() == "model request failed" {
		t.Fatalf("lost cause: %v", err)
	}
}

func TestHTTPErrorIncludesBody(t *testing.T) {
	for _, tc := range []struct {
		name string
		code int
		body string
		want string
	}{
		{"json", http.StatusBadRequest, `{"error":{"code":400,"message":"context length exceeded"}}`, "HTTP 400: context length exceeded"},
		{"metadata", http.StatusBadRequest, `{"error":{"code":400,"message":"Provider returned error","metadata":{"raw":"max tokens 131072"}}}`, "HTTP 400: Provider returned error (max tokens 131072)"},
		{"plain", http.StatusBadGateway, "upstream\nreset", "HTTP 502: upstream reset"},
		{"empty", http.StatusBadRequest, "", "model endpoint rejected request: HTTP 400"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.code)
				fmt.Fprint(w, tc.body)
			}))
			defer srv.Close()
			client, err := New(Config{Endpoint: srv.URL + "/v1/chat/completions", Model: "m", APIKey: "k", AllowLoopbackHTTP: true})
			if err != nil {
				t.Fatal(err)
			}
			_, err = client.Decide(t.Context(), contract.Input{RequireUsage: true})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("%s: got %v, want %q", tc.name, err, tc.want)
			}
			if tc.body == "" && err.Error() != tc.want {
				t.Fatalf("%s: got %q, want %q", tc.name, err.Error(), tc.want)
			}
		})
	}
}

func TestUpstreamErrorIncludesMessage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"error":{"code":400,"message":"bad prompt"}}`)
	}))
	defer srv.Close()
	client, err := New(Config{Endpoint: srv.URL + "/v1/chat/completions", Model: "m", APIKey: "k", AllowLoopbackHTTP: true})
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Decide(t.Context(), contract.Input{RequireUsage: true})
	if !errors.Is(err, ErrUpstream) || !strings.Contains(err.Error(), "bad prompt") {
		t.Fatalf("got %v", err)
	}
}

func TestReasoningEffortSent(t *testing.T) {
	for _, effort := range []string{"max", ""} {
		var body string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			body = string(b)
			fmt.Fprint(w, `{"choices":[{"finish_reason":"stop","message":{"content":"done"}}],"usage":{"total_tokens":1,"cost":0}}`)
		}))
		client, err := New(Config{Endpoint: srv.URL + "/v1/chat/completions", Model: "m", APIKey: "k", AllowLoopbackHTTP: true, ReasoningEffort: effort})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := client.Decide(t.Context(), contract.Input{}); err != nil {
			t.Fatal(err)
		}
		srv.Close()
		sent := strings.Contains(body, `"reasoning":{"effort":"max"}`)
		if sent != (effort == "max") || (effort == "" && strings.Contains(body, `"reasoning"`)) {
			t.Fatalf("effort %q: body %s", effort, body)
		}
	}
}
