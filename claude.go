package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/anthropics/anthropic-sdk-go"
)

// defaultModel is the model qc uses when neither -model nor
// QUICKCLAUDE_MODEL is set.
const defaultModel = string(anthropic.ModelClaudeSonnet5)

// claudeClient implements LLMClient using the Anthropic Messages API.
type claudeClient struct {
	client anthropic.Client
}

// newClaudeClient constructs a client using the SDK's normal credential
// resolution (ANTHROPIC_API_KEY, an `ant auth login` profile, or WIF).
func newClaudeClient() *claudeClient {
	return &claudeClient{client: anthropic.NewClient()}
}

func claudeParams(req AnswerRequest) anthropic.MessageNewParams {
	params := anthropic.MessageNewParams{
		Model:     anthropic.Model(req.Model),
		MaxTokens: req.MaxTokens,
		System:    []anthropic.TextBlockParam{{Text: req.System}},
		Messages:  []anthropic.MessageParam{anthropic.NewUserMessage(anthropic.NewTextBlock(req.Prompt))},
	}
	if req.Effort != "" {
		params.OutputConfig = anthropic.OutputConfigParam{
			Effort: anthropic.OutputConfigEffort(req.Effort),
		}
	}
	return params
}

func (c *claudeClient) StreamAnswer(ctx context.Context, req AnswerRequest, onText func(string)) error {
	stream := c.client.Messages.NewStreaming(ctx, claudeParams(req))
	for stream.Next() {
		event := stream.Current()
		if delta, ok := event.AsAny().(anthropic.ContentBlockDeltaEvent); ok {
			if text, ok := delta.Delta.AsAny().(anthropic.TextDelta); ok {
				onText(text.Text)
			}
		}
	}
	if err := stream.Err(); err != nil {
		return claudeError(err)
	}
	return nil
}

func (c *claudeClient) Answer(ctx context.Context, req AnswerRequest) (string, error) {
	msg, err := c.client.Messages.New(ctx, claudeParams(req))
	if err != nil {
		return "", claudeError(err)
	}
	var sb strings.Builder
	for _, block := range msg.Content {
		if text, ok := block.AsAny().(anthropic.TextBlock); ok {
			sb.WriteString(text.Text)
		}
	}
	return sb.String(), nil
}

// claudeError turns an SDK error into a user-presentable one. Known API
// status codes get a friendly, Claude-specific hint; anything else passes
// through unchanged.
func claudeError(err error) error {
	var apiErr *anthropic.Error
	if errors.As(err, &apiErr) {
		switch apiErr.StatusCode {
		case 401:
			return errors.New("authentication failed — set ANTHROPIC_API_KEY, or run `ant auth login`")
		case 429:
			return errors.New("rate limited — try again in a moment")
		default:
			return fmt.Errorf("API error (%d): %w", apiErr.StatusCode, err)
		}
	}
	return err
}
