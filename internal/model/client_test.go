package model

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kmesiab/go-incident-harness/internal/contract"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestOpenRouterSessionHeader(t *testing.T) {
	for _, endpoint := range []string{"https://openrouter.ai/api/v1/chat/completions", "https://other.example/chat", "https://openrouter.ai.other.example/chat"} {
		t.Run(endpoint, func(t *testing.T) {
			client, err := New(Config{Endpoint: endpoint, Model: "m", APIKey: "k"})
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			client.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				got = append(got, r.Header.Get("X-Session-Id"))
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"choices":[{"finish_reason":"stop","message":{"content":"done"}}]}`))}, nil
			})
			for _, id := range []string{"run-a", "run-a", "run-b", ""} {
				if _, err := client.Decide(t.Context(), contract.Input{RunID: id}); err != nil {
					t.Fatal(err)
				}
			}
			want := []string{"", "", "", ""}
			if endpoint == "https://openrouter.ai/api/v1/chat/completions" {
				want = []string{"run-a", "run-a", "run-b", ""}
			}
			for i := range want {
				if got[i] != want[i] {
					t.Fatalf("request %d: got %q, want %q", i, got[i], want[i])
				}
			}
		})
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

func TestRetryableFailuresAreRequestFailures(t *testing.T) {
	for _, tc := range []struct {
		name  string
		code  int
		body  string
		retry bool
		after string
	}{
		{"503", http.StatusServiceUnavailable, "", true, ""},
		{"429", http.StatusTooManyRequests, `{"error":{"code":429,"message":"slow down"}}`, true, ""},
		{"body 502", http.StatusOK, `{"error":{"code":502,"message":"down"}}`, true, ""},
		{"choice 504", http.StatusOK, `{"choices":[{"finish_reason":"error","error":{"code":504,"message":"timeout"}}]}`, true, ""},
		{"400", http.StatusBadRequest, `{"error":{"code":400,"message":"bad"}}`, false, ""},
		{"503 Retry-After", http.StatusServiceUnavailable, "", false, "30"},
		{"body Retry-After", http.StatusOK, `{"error":{"code":429}}`, false, "30"},
		{"choice Retry-After", http.StatusOK, `{"choices":[{"error":{"code":502}}]}`, false, "30"},
	} {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			if tc.after != "" {
				w.Header().Set("Retry-After", tc.after)
			}
			w.WriteHeader(tc.code)
			fmt.Fprint(w, tc.body)
		}))
		client, err := New(Config{Endpoint: srv.URL + "/v1/chat/completions", Model: "m", APIKey: "k", AllowLoopbackHTTP: true})
		if err != nil {
			t.Fatal(err)
		}
		d, err := client.Decide(t.Context(), contract.Input{})
		srv.Close()
		if err == nil || errors.Is(err, contract.ErrModelRequest) != tc.retry || calls.Load() != 1 || d.Unmetered != 1 {
			t.Fatalf("%s: %+v %v calls=%d", tc.name, d, err, calls.Load())
		}
	}
}

func TestTruncatedResponseRespectsStatusAndRetryAfter(t *testing.T) {
	for _, tc := range []struct {
		status int
		after  string
		retry  bool
	}{
		{http.StatusOK, "", true},
		{http.StatusOK, "30", false},
		{http.StatusUnauthorized, "", false},
		{http.StatusServiceUnavailable, "30", false},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", "100")
			if tc.after != "" {
				w.Header().Set("Retry-After", tc.after)
			}
			w.WriteHeader(tc.status)
			fmt.Fprint(w, "partial")
		}))
		client, err := New(Config{Endpoint: srv.URL + "/chat", Model: "m", APIKey: "k", AllowLoopbackHTTP: true})
		if err != nil {
			t.Fatal(err)
		}
		_, err = client.Decide(t.Context(), contract.Input{})
		srv.Close()
		if err == nil || errors.Is(err, contract.ErrModelRequest) != tc.retry {
			t.Fatalf("HTTP %d Retry-After %q: %v", tc.status, tc.after, err)
		}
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
		if strings.Contains(body, `"reasoning":{"effort":"max"}`) != (effort == "max") || (effort == "" && strings.Contains(body, `"reasoning"`)) {
			t.Fatalf("effort %q: body %s", effort, body)
		}
	}
}

func TestRequestTimeoutRetriesWithoutCancellingRun(t *testing.T) {
	// A listener that accepts but never replies: the per-request timeout must fire.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { conn.Close() })
		}
	}()
	client, err := New(Config{
		Endpoint: "http://" + ln.Addr().String() + "/v1/chat/completions", Model: "m", APIKey: "k",
		AllowLoopbackHTTP: true, RequestTimeout: 50 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	_, err = client.Decide(ctx, contract.Input{RequireUsage: true})
	if !errors.Is(err, contract.ErrModelRequest) {
		t.Fatalf("want retryable ErrModelRequest, got %v", err)
	}
	if ctx.Err() != nil {
		t.Fatalf("run context must stay alive, got %v", ctx.Err())
	}
}

func TestDefaultRequestTimeoutApplied(t *testing.T) {
	c, err := New(Config{Endpoint: "https://openrouter.ai/api/v1/chat/completions", Model: "m", APIKey: "k"})
	if err != nil {
		t.Fatal(err)
	}
	if c.cfg.RequestTimeout != defaultRequestTimeout {
		t.Fatalf("want %v, got %v", defaultRequestTimeout, c.cfg.RequestTimeout)
	}
}
