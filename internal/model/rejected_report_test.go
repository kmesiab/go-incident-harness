package model

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/kmesiab/go-incident-harness/internal/contract"
)

func TestRejectedFinalTextAvailableForRedactedAudit(t *testing.T) {
	const text = "rejected assistant text with synthetic-private-value"
	for _, tc := range []struct {
		name, finish, content, diagnostic, reason string
		want                                      error
	}{
		{"missing calls", "tool_calls", text, text, "tool_call_count", ErrProtocol},
		{"unknown finish", "unexpected-finish", text, text, "finish_reason_other", ErrProtocol},
		{"empty report", "stop", "  ", "  ", "tool_call_count", ErrProtocol},
		{"truncated report", "length", text, text, "finish_length", ErrProtocol},
		{"blocked report", "content_filter", text, "", "blocked", ErrResponseBlocked},
		{"provider failure", "error", text, "", "failure", ErrUpstream},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := fixture(t, func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"choices": []any{map[string]any{"finish_reason": tc.finish, "message": map[string]any{"content": tc.content}}},
					"usage":   map[string]int{"total_tokens": 27},
				})
			})
			d, err := client.Decide(context.Background(), contract.Input{})
			if !errors.Is(err, tc.want) || !strings.Contains(err.Error(), tc.reason) ||
				strings.Contains(err.Error(), "synthetic-private-value") || strings.Contains(err.Error(), "unexpected-finish") ||
				d.Diagnostic != tc.diagnostic || d.Tokens != 27 || d.Report != "" || d.Content != "" || len(d.Calls) != 0 {
				t.Fatalf("unexpected rejected report decision: %+v err=%v", d, err)
			}
		})
	}
}
