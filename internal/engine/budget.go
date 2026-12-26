package engine

import (
	"errors"
	"math"

	"github.com/kmesiab/go-incident-harness/internal/contract"
)

// runBudget implements the optional cumulative token limit, independent of
// provider response limits. Provider usage is accounted even on errors.
type runBudget struct{ maxTokens int }

func (b runBudget) remaining(out contract.RunResult) (int, error) {
	if b.maxTokens == 0 {
		return 0, nil
	}
	remaining := b.maxTokens - out.Tokens
	if remaining <= 0 {
		return 0, errors.New("token limit exhausted")
	}
	return remaining, nil
}
func (b runBudget) account(out *contract.RunResult, tokens, remaining int) error {
	out.Iterations++
	if tokens > 0 {
		if tokens > math.MaxInt-out.Tokens {
			out.Tokens = math.MaxInt
		} else {
			out.Tokens += tokens
		}
	}
	if b.maxTokens > 0 && tokens > remaining {
		return errors.New("provider exceeded remaining token allowance")
	}
	return nil
}
func (b runBudget) acceptsUsage(tokens int) bool { return b.maxTokens == 0 || tokens > 0 }
