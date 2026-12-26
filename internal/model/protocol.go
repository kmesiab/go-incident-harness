package model

import "encoding/json"

// Chat Completions protocol vocabulary. Tool names and argument keys are
// reused in the advertised schema, history reconstruction, and parser.
const (
	toolCommand       = "command"
	fieldShell        = "shell"
	toolFunction      = "function"
	schemaObject      = "object"
	schemaString      = "string"
	schemaType        = "type"
	schemaDescription = "description"
	roleSystem        = "system"
	roleUser          = "user"
	roleAssistant     = "assistant"
	roleTool          = "tool"
	toolChoiceAuto    = "auto"
	finishToolCalls   = "tool_calls"
	finishStop        = "stop"
	mediaTypeJSON     = "application/json"
	invalidInput      = "invalid_input"
	invalidRequest    = "invalid_request"
)

type message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content,omitempty"`
	ToolCalls  []toolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
}
type parameters struct {
	Type                 string                       `json:"type"`
	Properties           map[string]map[string]string `json:"properties"`
	Required             []string                     `json:"required"`
	AdditionalProperties bool                         `json:"additionalProperties"`
}
type function struct {
	Name        string     `json:"name"`
	Description string     `json:"description"`
	Parameters  parameters `json:"parameters"`
}
type tool struct {
	Type     string   `json:"type"`
	Function function `json:"function"`
}

func newTool(name, description string, properties map[string]map[string]string, required ...string) tool {
	return tool{Type: toolFunction, Function: function{Name: name, Description: description, Parameters: parameters{Type: schemaObject, Properties: properties, Required: required}}}
}

type request struct {
	Model             string    `json:"model"`
	Messages          []message `json:"messages"`
	Tools             []tool    `json:"tools"`
	ToolChoice        string    `json:"tool_choice"`
	ParallelToolCalls bool      `json:"parallel_tool_calls"`
}
type toolCall struct {
	ID       string `json:"id,omitempty"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}
type choice struct {
	FinishReason string `json:"finish_reason"`
	Message      struct {
		Content   string          `json:"content"`
		ToolCalls []toolCall      `json:"tool_calls"`
		Refusal   json.RawMessage `json:"refusal"`
	} `json:"message"`
}
type response struct {
	// Decode usage independently of malformed choices so we can preserve known usage.
	Choices json.RawMessage `json:"choices"`
	Error   json.RawMessage `json:"error"`
	Usage   struct {
		TotalTokens int `json:"total_tokens"`
	} `json:"usage"`
}
