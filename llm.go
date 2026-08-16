package main

import "context"

// AnswerRequest is a provider-agnostic description of what to ask the
// model. System and Prompt mirror the system/user message split that's
// close to universal across chat-completion APIs.
//
// Effort is a best-effort hint whose exact vocabulary is provider-defined
// (Claude's scale is "low", "medium", "high", "xhigh", "max"); an
// implementation that has no notion of reasoning effort just ignores it. An
// empty Effort means "no preference," same convention as an empty System.
type AnswerRequest struct {
	Model     string
	Effort    string
	MaxTokens int64
	System    string
	Prompt    string
}

// LLMClient is the abstraction qc talks to for getting an answer out of a
// model. StreamAnswer delivers the response incrementally via onText, which
// may be called any number of times with arbitrary chunk boundaries.
// Answer waits for the complete response instead. Both return an error
// that's already suitable to show the user directly.
type LLMClient interface {
	StreamAnswer(ctx context.Context, req AnswerRequest, onText func(string)) error
	Answer(ctx context.Context, req AnswerRequest) (string, error)
}
