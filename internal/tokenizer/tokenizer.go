// Package tokenizer provides a fast, dependency-free token estimator.
//
// The gateway uses it for pre-request quota enforcement and RAG chunk sizing.
// Actual provider-reported usage is always preferred for post-request billing;
// this estimator only needs to be conservative enough to avoid overspend.
package tokenizer

import (
	"strings"
	"unicode"

	"github.com/Herutriana44/HeLLM/internal/models"
)

// Estimate returns the approximate number of tokens in text.
//
// Heuristics (documented as a known limitation in the README):
//   - runs of latin/digit characters cost one token per four characters
//   - CJK, Hangul and other wide runes cost roughly one token each
//   - every punctuation mark costs one token
func Estimate(text string) int {
	if text == "" {
		return 0
	}
	total := 0
	run := 0
	flush := func() {
		if run > 0 {
			total += (run + 3) / 4
			run = 0
		}
	}
	for _, r := range text {
		switch {
		case unicode.Is(unicode.Han, r), unicode.Is(unicode.Hangul, r), unicode.Is(unicode.Hiragana, r), unicode.Is(unicode.Katakana, r):
			flush()
			total++
		case unicode.IsLetter(r), unicode.IsDigit(r):
			run++
		case unicode.IsSpace(r):
			flush()
		default:
			flush()
			total++
		}
	}
	flush()
	if total == 0 {
		return 1
	}
	return total
}

// EstimateMessages estimates prompt tokens for a full conversation, including
// a small per-message overhead for role markers.
func EstimateMessages(messages []models.Message) int {
	total := 0
	for _, m := range messages {
		total += Estimate(m.Content) + 4
		total += Estimate(m.Name)
		total += Estimate(m.ToolCallID)
		for _, tc := range m.ToolCalls {
			total += Estimate(tc.Function.Name) + Estimate(tc.Function.Arguments) + 4
		}
	}
	return total
}

// EstimateJSON estimates tokens for a serialized JSON payload (tool schemas).
func EstimateJSON(payload []byte) int {
	return Estimate(string(payload))
}

// Truncate cuts text so that it does not exceed maxTokens (approximate).
func Truncate(text string, maxTokens int) string {
	if maxTokens <= 0 {
		return text
	}
	if Estimate(text) <= maxTokens {
		return text
	}
	// Binary search on rune boundaries for the largest prefix within budget.
	runes := []rune(text)
	lo, hi := 0, len(runes)
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if Estimate(string(runes[:mid])) <= maxTokens {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return strings.TrimSpace(string(runes[:lo]))
}
