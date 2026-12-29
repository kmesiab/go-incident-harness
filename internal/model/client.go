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
	maxErrorBodyBytes   = 4 << 10
	maxErrorDetailBytes = 512
)

type Config struct {
	Endpoint          string
	Model             string
	APIKey            string
	AllowLoopbackHTTP bool
	// ReasoningEffort is sent as-is; the provider rejects values it does not support.
	ReasoningEffort string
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
	return &Client{cfg: cfg, http: &http.Client{
		Transport:     tr,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

func protocolError(code string) error { return fmt.Errorf("%w: %s", contract.ErrModelProtocol, code) }

var ErrInvalidRequest = errors.New("invalid local model request: invalid_input")

var ErrTransport = contract.ErrModelRequest

func transportError(err error) error {
	if err == nil {
		return ErrTransport
	}
	return fmt.Errorf("%w: %v", ErrTransport, err)
}

var ErrResponseBlocked = errors.New("model response was blocked")
var ErrUpstream = errors.New("model provider reported a failure")

func (c *Client) Decide(ctx context.Context, in contract.Input) (contract.Decision, error) {
	body, err := buildRequest(c.cfg.Model, in)
	if err != nil {
		return contract.Decision{}, err
	}
	if c.cfg.ReasoningEffort != "" {
		body.Reasoning = &reasoning{Effort: c.cfg.ReasoningEffort}
	}
	var pending contract.Decision
	reqBody, err := json.Marshal(body)
	if err != nil {
		return pending, ErrInvalidRequest
	}
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.Endpoint, bytes.NewReader(reqBody))
		if err != nil {
			return pending, transportError(err)
		}
		req.Header.Set("Authorization", "Bearer "+c.cfg.APIKey)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		if err := ctx.Err(); err != nil {
			return pending, err
		}
		pending.Unmetered++
		pending.Uncosted++
		resp, err := c.http.Do(req)
		retry := !in.RequireUsage && attempt < 2
		if err != nil {
			if ctx.Err() != nil {
				return pending, ctx.Err()
			}
			if retry {
				select {
				case <-ctx.Done():
					return pending, ctx.Err()
				case <-time.After(time.Second << attempt):
					continue
				}
			}
			return pending, transportError(err)
		}
		retry = retry && resp.Header.Get("Retry-After") == ""
		var raw []byte
		code := resp.StatusCode
		if code == http.StatusOK {
			raw, err = io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
			if err != nil {
				resp.Body.Close()
				if ctx.Err() != nil {
					return pending, ctx.Err()
				}
				if retry {
					select {
					case <-ctx.Done():
						return pending, ctx.Err()
					case <-time.After(time.Second << attempt):
						continue
					}
				}
				return pending, transportError(err)
			}
			if len(raw) > maxResponseBytes {
				resp.Body.Close()
				return pending, errors.New("model response exceeds 2 MiB; provider usage unavailable")
			}
			if retry {
				var seen struct {
					Error   *apiError
					Choices []choice
				}
				if json.Unmarshal(raw, &seen) == nil {
					if seen.Error == nil && len(seen.Choices) > 0 {
						seen.Error = seen.Choices[0].Error
					}
					if seen.Error != nil {
						code = seen.Error.Code
					}
				}
			}
		}
		if retry && (code == 408 || code == 429 || code == 502 || code == 503 || code == 504) {
			resp.Body.Close()
			select {
			case <-ctx.Done():
				return pending, ctx.Err()
			case <-time.After(time.Second << attempt):
				continue
			}
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return pending, httpError(resp.StatusCode, resp.Body)
		}
		d, err := decodeResponse(raw)
		d.Unmetered, d.Uncosted = pending.Unmetered, pending.Uncosted
		if d.Tokens > 0 {
			d.Unmetered--
		}
		if d.Cost != "" {
			d.Uncosted--
		}
		return d, err
	}
}

func httpError(code int, body io.Reader) error {
	raw, _ := io.ReadAll(io.LimitReader(body, maxErrorBodyBytes))
	detail := errorDetail(raw)
	if detail == "" {
		return fmt.Errorf("model endpoint rejected request: HTTP %d", code)
	}
	return fmt.Errorf("model endpoint rejected request: HTTP %d: %s", code, detail)
}

func errorDetail(raw []byte) string {
	var seen struct {
		Error *apiError `json:"error"`
	}
	msg := string(raw)
	if json.Unmarshal(raw, &seen) == nil && seen.Error != nil {
		if formatted := formatAPIError(seen.Error); formatted != "" {
			msg = formatted
		}
	}
	return trimDetail(msg)
}

func formatAPIError(e *apiError) string {
	if e == nil {
		return ""
	}
	msg := strings.TrimSpace(e.Message)
	raw := strings.TrimSpace(e.Metadata.Raw)
	if msg != "" && raw != "" {
		return msg + " (" + raw + ")"
	}
	if msg != "" {
		return msg
	}
	return raw
}

func trimDetail(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > maxErrorDetailBytes {
		return s[:maxErrorDetailBytes] + "..."
	}
	return s
}

func upstreamError(e *apiError) error {
	if detail := trimDetail(formatAPIError(e)); detail != "" {
		return fmt.Errorf("%w: %s", ErrUpstream, detail)
	}
	return ErrUpstream
}
