package engine

import (
	"math"
	"testing"

	"github.com/kmesiab/go-incident-harness/internal/contract"
)

func TestRunBudgetAccounting(t *testing.T) {
	b := runBudget{maxTokens: 10}
	out := contract.RunResult{}
	remaining, err := b.remaining(out)
	if err != nil || remaining != 10 || b.account(&out, 6, remaining) != nil {
		t.Fatal("first turn failed")
	}
	remaining, err = b.remaining(out)
	if err != nil || remaining != 4 || b.account(&out, 5, remaining) == nil {
		t.Fatal("exceeded budget was not rejected")
	}
	if out.Tokens != 11 || out.Iterations != 2 {
		t.Fatalf("actual usage not recorded: %+v", out)
	}
	if _, err := b.remaining(out); err == nil {
		t.Fatal("exhausted budget accepted")
	}
}
func TestUnlimitedBudgetSaturatesAccounting(t *testing.T) {
	b := runBudget{}
	out := contract.RunResult{Tokens: math.MaxInt - 1}
	remaining, err := b.remaining(out)
	if err != nil || remaining != 0 || !b.acceptsUsage(0) || b.account(&out, 10, remaining) != nil {
		t.Fatal("unlimited budget rejected")
	}
	if out.Tokens != math.MaxInt || out.Iterations != 1 {
		t.Fatalf("counter overflow: %+v", out)
	}
}
