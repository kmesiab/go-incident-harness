package model

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/kmesiab/go-incident-harness/internal/contract"
)

const (
	maxResponseBytes    = 2 << 20
	maxErrorDetailBytes = 512
	// defaultRequestTimeout bounds a single model request so one hung connection
	// cannot consume the engine's whole run budget. The engine retries the
	// resulting failure like any other.
	defaultRequestTimeout = 5 * time.Minute
)

type Config struct {
	Endpoint          string
	Model             string
	APIKey            string
	AllowLoopbackHTTP bool
	// ReasoningEffort is sent as-is; the provider rejects values it does not support.
	ReasoningEffort string
	// RequestTimeout bounds one request; New applies defaultRequestTimeout when it is not positive.
	RequestTimeout time.Duration
}
type Client struct {
	cfg  Config
	http *http.Client
}

func New(cfg Config) (*Client, error) {
	if !contract.ValidEndpoint(cfg.Endpoint, cfg.AllowLoopbackHTTP) {
		return nil, errors.New("invalid model endpoint")
	}
	if strings.TrimSpace(cfg.Model) == "" || strings.TrimSpace(cfg.APIKey) == "" || strings.ContainsAny(cfg.APIKey, "\r\n") {
		return nil, errors.New("valid model and API key required")
	}
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return nil, errors.New("unsupported default HTTP transport")
	}
	tr := base.Clone()
	tr.MaxResponseHeaderBytes = 64 << 10
	// Do not send explicitly local HTTP connections through environment proxies.
	if strings.HasPrefix(strings.ToLower(cfg.Endpoint), "http:") {
		tr.Proxy = nil
	}
	if cfg.RequestTimeout <= 0 {
		cfg.RequestTimeout = defaultRequestTimeout
	}
	return &Client{cfg: cfg, http: &http.Client{
		Transport:     tr,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

func protocolError(code string) error { return fmt.Errorf("%w: %s", contract.ErrModelProtocol, code) }

var ErrInvalidRequest = errors.New("invalid local model request: invalid_input")
var ErrResponseBlocked = errors.New("model response was blocked")
var ErrUpstream = errors.New("model provider reported a failure")

// Statuses that mean "try again later". The engine owns retrying them.
var retryable = map[int]bool{408: true, 429: true, 502: true, 503: true, 504: true}

// failed marks a request the engine may retry on a later turn.
func failed(err error) error { return fmt.Errorf("%w: %v", contract.ErrModelRequest, err) }

// Decide sends one request. It does not retry; the engine decides whether to.
func (c *Client) Decide(ctx context.Context, in contract.Input) (contract.Decision, error) {
	pending := contract.Decision{Unmetered: 1, Uncosted: 1}
	body, err := buildRequest(c.cfg.Model, in)
	if err != nil {
		return contract.Decision{}, err
	}
	if c.cfg.ReasoningEffort != "" {
		body.Reasoning = &reasoning{Effort: c.cfg.ReasoningEffort}
	}
	reqBody, err := json.Marshal(body)
	if err != nil {
		return contract.Decision{}, ErrInvalidRequest
	}
	reqCtx, cancel := context.WithTimeout(ctx, c.cfg.RequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, c.cfg.Endpoint, bytes.NewReader(reqBody))
	if err != nil {
		return contract.Decision{}, err
	}
	req.Header.Set("Authorization", "Bearer "+c.cfg.APIKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if req.URL.Scheme == "https" && strings.EqualFold(req.URL.Hostname(), "openrouter.ai") && in.RunID != "" {
		req.Header.Set("X-Session-Id", in.RunID)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return pending, cmpErr(ctx, failed(err))
	}
	defer resp.Body.Close()
	retryAfter := resp.Header.Get("Retry-After") != ""
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if resp.StatusCode != http.StatusOK {
		err := statusError(resp.StatusCode, raw)
		if retryable[resp.StatusCode] && !retryAfter {
			err = failed(err)
		}
		return pending, cmpErr(ctx, err)
	}
	if err != nil {
		if !retryAfter {
			err = failed(err)
		}
		return pending, cmpErr(ctx, err)
	}
	if len(raw) > maxResponseBytes {
		return pending, errors.New("model response exceeds 2 MiB; provider usage unavailable")
	}
	d, err := decodeResponse(raw)
	if d.Tokens <= 0 {
		d.Unmetered = 1
	}
	if d.Cost == "" {
		d.Uncosted = 1
	}
	var up *upstreamError
	if !retryAfter && errors.As(err, &up) && retryable[up.code] {
		err = failed(err)
	}
	return d, err
}

// cmpErr reports cancellation instead of the transport error it caused.
func cmpErr(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

func statusError(code int, raw []byte) error {
	var body struct{ Error *apiError }
	msg := clip(string(raw))
	if json.Unmarshal(raw, &body) == nil && body.Error != nil {
		msg = body.Error.text()
	}
	if msg == "" {
		return fmt.Errorf("model endpoint rejected request: HTTP %d", code)
	}
	return fmt.Errorf("model endpoint rejected request: HTTP %d: %s", code, msg)
}

// text is the provider's error message, with OpenRouter's upstream detail when present.
func (e *apiError) text() string {
	if e == nil {
		return ""
	}
	msg := strings.TrimSpace(e.Message)
	if raw := strings.TrimSpace(e.Metadata.Raw); raw != "" {
		msg = strings.TrimSpace(msg + " (" + raw + ")")
	}
	return clip(msg)
}

func clip(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > maxErrorDetailBytes {
		return s[:maxErrorDetailBytes] + "..."
	}
	return s
}

type upstreamError struct {
	code int
	msg  string
}

func (e *upstreamError) Error() string {
	if e.msg == "" {
		return ErrUpstream.Error()
	}
	return ErrUpstream.Error() + ": " + e.msg
}
func (e *upstreamError) Unwrap() error { return ErrUpstream }

func upstream(e *apiError) error {
	if e == nil {
		return &upstreamError{}
	}
	return &upstreamError{code: e.Code, msg: e.text()}
}
