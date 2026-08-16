package main

import (
	"errors"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go"
)

func TestClaudeParamsReflectsRequest(t *testing.T) {
	req := AnswerRequest{
		Model:     "claude-opus-5",
		Effort:    "high",
		MaxTokens: 2048,
		System:    "Always answer in haiku.",
		Prompt:    "how do I list files",
	}
	params := claudeParams(req)

	if string(params.Model) != "claude-opus-5" {
		t.Errorf("Model = %q, want claude-opus-5", params.Model)
	}
	if params.MaxTokens != 2048 {
		t.Errorf("MaxTokens = %d, want 2048", params.MaxTokens)
	}
	if params.OutputConfig.Effort != "high" {
		t.Errorf("OutputConfig.Effort = %q, want high", params.OutputConfig.Effort)
	}
	if len(params.Messages) != 1 || len(params.Messages[0].Content) != 1 || params.Messages[0].Content[0].OfText == nil {
		t.Fatalf("expected a single user text message, got %+v", params.Messages)
	}
	if got := params.Messages[0].Content[0].OfText.Text; got != "how do I list files" {
		t.Errorf("message text = %q, want %q", got, "how do I list files")
	}
	if len(params.System) != 1 || params.System[0].Text != "Always answer in haiku." {
		t.Errorf("System = %+v, want exactly the request's System text (claudeParams no longer assembles it)", params.System)
	}
}

func TestClaudeParamsOmitsEffortWhenEmpty(t *testing.T) {
	params := claudeParams(AnswerRequest{Model: "claude-sonnet-5", MaxTokens: 1024, System: "sys", Prompt: "question"})
	if params.OutputConfig.Effort != "" {
		t.Errorf("expected empty effort to leave OutputConfig unset, got %q", params.OutputConfig.Effort)
	}
}

func TestClaudeErrorMapsKnownStatusCodes(t *testing.T) {
	cases := []struct {
		status     int
		wantSubstr string
	}{
		{401, "ANTHROPIC_API_KEY"},
		{429, "rate limited"},
		{500, "API error (500)"},
	}
	for _, c := range cases {
		got := claudeError(&anthropic.Error{StatusCode: c.status})
		if !strings.Contains(got.Error(), c.wantSubstr) {
			t.Errorf("claudeError(status=%d) = %q, want substring %q", c.status, got.Error(), c.wantSubstr)
		}
	}
}

func TestClaudeErrorPassesThroughNonAPIErrors(t *testing.T) {
	orig := errors.New("boom")
	if got := claudeError(orig); got != orig {
		t.Errorf("expected a non-API error to pass through unchanged, got %v", got)
	}
}
