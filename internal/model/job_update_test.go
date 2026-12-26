package model

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/kmesiab/go-incident-harness/internal/contract"
)

// Job observations are ordinary data messages inserted after the complete
// native tool batch. They never rewrite previous tool results or policy text.
func TestJobUpdatesPreserveNativeHistory(t *testing.T) {
	history := []contract.Exchange{
		{Batch: 1, ToolCallID: "one", Command: contract.Command{Shell: "start"}, Result: contract.Result{ExitCode: -1, Running: true}},
		{Batch: 1, ToolCallID: "two", Command: contract.Command{Shell: "check"}, Result: contract.Result{Stdout: "checked"}},
		{Batch: 3, ToolCallID: "three", Command: contract.Command{Shell: "next"}, Result: contract.Result{Stdout: "next"}},
	}
	resultEvent := contract.Event{Kind: contract.EventJobResult, Batch: 1, ToolCallID: "one", Message: "complete", Result: &contract.Result{ExitCode: 4, Stdout: "observed-worker-data", EvidenceID: "abc"}}
	releaseEvent := contract.Event{Kind: contract.EventJobReleased, Batch: 1, ToolCallID: "one", Message: "capture removed"}
	in := contract.Input{Instructions: "operator instruction", Task: "task", History: history}
	base, err := buildRequest("test", in)
	if err != nil {
		t.Fatal(err)
	}
	in.JobUpdates = []contract.JobUpdate{
		{AfterExchange: 2, Event: resultEvent},
		{AfterExchange: 3, Event: releaseEvent},
	}
	req, err := buildRequest("test", in)
	if err != nil {
		t.Fatal(err)
	}
	if len(req.Messages) != len(base.Messages)+2 || !reflect.DeepEqual(req.Messages[:5], base.Messages[:5]) || !reflect.DeepEqual(req.Messages[6:8], base.Messages[5:]) || !reflect.DeepEqual(req.Tools, base.Tools) {
		t.Fatalf("job updates altered native history or tooling: %+v", req.Messages)
	}
	for _, i := range []int{5, 8} {
		if req.Messages[i].Role != roleUser || req.Messages[i].ToolCallID != "" || strings.Contains(req.Messages[0].Content, "observed-worker-data") {
			t.Fatalf("observation promoted to instructions or tool call: %+v", req.Messages[i])
		}
	}
	type notice struct {
		JobEvent contract.Event `json:"job_event"`
	}
	var observed notice
	if err := json.Unmarshal([]byte(req.Messages[5].Content), &observed); err != nil || !reflect.DeepEqual(observed.JobEvent, resultEvent) {
		t.Fatalf("result event changed: %+v, %v", observed, err)
	}
	var released notice
	if err := json.Unmarshal([]byte(req.Messages[8].Content), &released); err != nil || !reflect.DeepEqual(released.JobEvent, releaseEvent) {
		t.Fatalf("release event changed: %+v, %v", released, err)
	}
	in.JobUpdates[0].AfterExchange = 1 // splitting a parallel batch is invalid.
	if _, err := buildRequest("test", in); !errors.Is(err, ErrInvalidRequest) || errors.Is(err, contract.ErrModelProtocol) || !strings.Contains(err.Error(), invalidInput) {
		t.Fatalf("invalid local update boundary classified as provider protocol error: %v", err)
	}
}
