package model

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/kmesiab/go-incident-harness/internal/contract"
)

const defaultEndpoint = "https://api.openai.com/v1/chat/completions"
const maxResponseBytes = 2 << 20

type Config struct {
	Endpoint, Model, APIKey string
	AllowLoopbackHTTP       bool
}
type Client struct {
	cfg  Config
	http *http.Client
}

func New(cfg Config) (*Client, error) {
	cfg.Endpoint = cmp.Or(cfg.Endpoint, defaultEndpoint)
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
	return &Client{cfg: cfg, http: &http.Client{
		Transport:     tr,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

var ErrProtocol = contract.ErrModelProtocol

func protocolError(code string) error { return fmt.Errorf("%w: %s", ErrProtocol, code) }

var ErrInvalidRequest = errors.New("invalid local model request: " + invalidInput)

var ErrTransport = errors.New("model request failed")
var ErrStatus = errors.New("model endpoint rejected request")
var ErrResponseBlocked = errors.New("model response was blocked")
var ErrUpstream = errors.New("model provider reported a failure")
var ErrResponseTooLarge = errors.New("model response exceeds 2 MiB; provider usage unavailable")

func (c *Client) Decide(ctx context.Context, in contract.Input) (contract.Decision, error) {
	body, err := buildRequest(c.cfg.Model, in)
	if err != nil {
		return contract.Decision{}, err
	}
	var empty contract.Decision
	reqBody, err := json.Marshal(body)
	if err != nil {
		return empty, ErrInvalidRequest
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.Endpoint, bytes.NewReader(reqBody))
	if err != nil {
		return empty, ErrTransport
	}
	req.Header.Set("Authorization", "Bearer "+c.cfg.APIKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return empty, cmp.Or(ctx.Err(), ErrTransport)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return empty, fmt.Errorf("%w: HTTP %d", ErrStatus, resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return empty, cmp.Or(ctx.Err(), ErrTransport)
	}
	if len(raw) > maxResponseBytes {
		return empty, ErrResponseTooLarge
	}
	return decodeResponse(raw)
}
