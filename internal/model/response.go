package model

import (
	"encoding/json"
	"io"
	"strings"

	"github.com/kmesiab/go-incident-harness/internal/contract"
)

func hasPayload(raw json.RawMessage) bool {
	v := strings.TrimSpace(string(raw))
	return v != "" && v != "null" && v != `""`
}

func decodeResponse(raw []byte) (contract.Decision, error) {
	var out response
	if json.Unmarshal(raw, &out) != nil {
		return contract.Decision{}, protocolError("invalid_envelope")
	}
	// Report actual usage, including on malformed responses. The engine owns
	// cumulative budget acceptance and decides whether unknown usage is allowed.
	d := contract.Decision{Tokens: max(0, out.Usage.TotalTokens)}
	if hasPayload(out.Error) {
		return d, ErrUpstream
	}
	var choices []choice
	if json.Unmarshal(out.Choices, &choices) != nil {
		return d, protocolError("invalid_choices")
	}
	if len(choices) != 1 {
		return d, protocolError("choice_count")
	}
	choice := choices[0]
	if hasPayload(choice.Message.Refusal) {
		return d, ErrResponseBlocked
	}
	// Native assistant text is a final report; no special finish call is required.
	if choice.FinishReason == finishStop && len(choice.Message.ToolCalls) == 0 && strings.TrimSpace(choice.Message.Content) != "" {
		d.Report = choice.Message.Content
		return d, nil
	}
	switch choice.FinishReason {
	case finishToolCalls, finishStop:
		// Some compatible providers use "stop" with a valid tool call.
	case "length":
		d.Diagnostic = choice.Message.Content
		return d, protocolError("finish_length")
	case "content_filter":
		return d, ErrResponseBlocked
	case "error":
		return d, ErrUpstream
	default:
		if len(choice.Message.ToolCalls) == 0 {
			d.Diagnostic = choice.Message.Content
		}
		return d, protocolError("finish_reason_other")
	}
	if len(choice.Message.ToolCalls) == 0 {
		// Preserve the rejected assistant text, not an empty tool-call
		// representation. The engine redacts and bounds this diagnostic.
		d.Diagnostic = choice.Message.Content
		return d, protocolError("tool_call_count")
	}
	// Parse every command before returning a batch. A malformed batch never
	// partially executes; the diagnostic retains the actual rejected arguments.
	calls := make([]contract.CommandCall, 0, len(choice.Message.ToolCalls))
	ids := make(map[string]bool, len(choice.Message.ToolCalls))
	reject := func(call toolCall, code string) (contract.Decision, error) {
		// Pass the offending raw arguments to the engine for redaction.
		// Serializing the batch here would hide fields behind another JSON escape layer.
		d.Diagnostic = call.Function.Arguments
		return d, protocolError(code)
	}
	for _, call := range choice.Message.ToolCalls {
		if call.ID != "" && ids[call.ID] {
			return reject(call, "duplicate_tool_call_id")
		}
		ids[call.ID] = true
		if call.Type != toolFunction {
			return reject(call, "tool_type")
		}
		if call.Function.Name != toolCommand {
			return reject(call, "unsupported_tool")
		}
		args, ok := parseArguments(call.Function.Arguments, fieldShell)
		if !ok {
			return reject(call, "command_arguments")
		}
		calls = append(calls, contract.CommandCall{ID: call.ID, Command: contract.Command{Shell: args[fieldShell], CWD: contract.WorkerWorkspace}})
	}
	d.Calls = calls
	d.Content = choice.Message.Content
	return d, nil
}

// Parse exact object schema, rejecting duplicate keys, unknown fields, missing
// fields, nulls, non-string values and any trailing JSON.
func parseArguments(raw string, required ...string) (map[string]string, bool) {
	dec := json.NewDecoder(strings.NewReader(raw))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return nil, false
	}
	allowed := map[string]bool{}
	for _, key := range required {
		allowed[key] = true
	}
	out := map[string]string{}
	for dec.More() {
		t, e := dec.Token()
		k, ok := t.(string)
		if e != nil || !ok || !allowed[k] {
			return nil, false
		}
		if _, exists := out[k]; exists {
			return nil, false
		}
		v, e := dec.Token()
		s, ok := v.(string)
		if e != nil || !ok || strings.ContainsRune(s, 0) {
			return nil, false
		}
		out[k] = s
	}
	tok, err = dec.Token()
	if err != nil || tok != json.Delim('}') || len(out) != len(required) {
		return nil, false
	}
	if _, e := dec.Token(); e != io.EOF {
		return nil, false
	}
	return out, true
}
