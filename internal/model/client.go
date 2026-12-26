// Package model implements a host-side OpenAI-compatible Chat Completions client.
package model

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
	"strings"

	"github.com/kmesiab/go-incident-harness/internal/contract"
)

const defaultEndpoint = "https://api.openai.com/v1/chat/completions"
const maxResponseBytes = 2 << 20

type Config struct {
	Endpoint string
	Model    string
	APIKey   string
	// AllowLoopbackHTTP permits plaintext only to literal loopback addresses.
	// It is intended for a local model or integration test.
	AllowLoopbackHTTP bool
}

type Client struct {
	endpoint string
	model    string
	apiKey   string
	http     *http.Client
}

func New(cfg Config) (*Client, error) {
	if cfg.Endpoint == "" {
		cfg.Endpoint = defaultEndpoint
	}
	u, err := url.Parse(cfg.Endpoint)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" || u.Path == "" {
		return nil, errors.New("invalid model endpoint: expected absolute URL without credentials, query or fragment")
	}
	ip := net.ParseIP(u.Hostname())
	if u.Scheme != "https" && !(cfg.AllowLoopbackHTTP && u.Scheme == "http" && ip != nil && ip.IsLoopback()) {
		return nil, errors.New("model endpoint requires HTTPS or explicitly enabled literal loopback HTTP")
	}
	if strings.TrimSpace(cfg.Model) == "" {
		return nil, errors.New("model name required")
	}
	if strings.TrimSpace(cfg.APIKey) == "" || strings.ContainsAny(cfg.APIKey, "\r\n") {
		return nil, errors.New("valid model API key required")
	}
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return nil, errors.New("unsupported default HTTP transport")
	}
	tr := base.Clone()
	tr.MaxResponseHeaderBytes = 64 << 10
	// Do not send explicitly local HTTP connections through environment proxies.
	if u.Scheme == "http" {
		tr.Proxy = nil
	}
	return &Client{endpoint: u.String(), model: cfg.Model, apiKey: cfg.APIKey, http: &http.Client{
		Transport:     tr,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

var ErrProtocol = contract.ErrModelProtocol

// protocolError reports only local fixed codes; response content (including
// arbitrary finish reasons, tool names or arguments) is never echoed.
func protocolError(code string) error { return fmt.Errorf("%w: %s", ErrProtocol, code) }

// Request construction is a local harness error, never a provider response
// eligible for protocol correction.
var ErrInvalidRequest = errors.New("invalid local model request")

func requestError(code string) error { return fmt.Errorf("%w: %s", ErrInvalidRequest, code) }

var ErrTransport = errors.New("model request failed")
var ErrStatus = errors.New("model endpoint rejected request")
var ErrResponseBlocked = errors.New("model response was blocked")
var ErrUpstream = errors.New("model provider reported a failure")
var ErrResponseTooLarge = errors.New("model response exceeds 2 MiB; provider usage unavailable")

// Decide constructs one chat request, submits it through the authenticated
// transport, and decodes the provider response.
func (c *Client) Decide(ctx context.Context, in contract.Input) (contract.Decision, error) {
	body, err := buildRequest(c.model, in)
	if err != nil {
		return contract.Decision{}, err
	}
	raw, err := c.complete(ctx, body)
	if err != nil {
		return contract.Decision{}, err
	}
	return decodeResponse(raw)
}

func (c *Client) complete(ctx context.Context, body request) ([]byte, error) {
	reqBody, err := json.Marshal(body)
	if err != nil {
		return nil, requestError(invalidRequest)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(reqBody))
	if err != nil {
		return nil, ErrTransport
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Content-Type", mediaTypeJSON)
	req.Header.Set("Accept", mediaTypeJSON)
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, ErrTransport
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: HTTP %d", ErrStatus, resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, ErrTransport
	}
	if len(raw) > maxResponseBytes {
		return nil, ErrResponseTooLarge
	}
	return raw, nil
}

var _ contract.Model = (*Client)(nil)
