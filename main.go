// Command quickclaude (qc) asks Claude a quick, one-shot question from the
// command line — typically "how do I do X on the command line".
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/anthropics/anthropic-sdk-go"
)

const version = "0.1.0"

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("qc", flag.ContinueOnError)
	fs.SetOutput(stderr)

	model := fs.String("model", envOr("QUICKCLAUDE_MODEL", string(anthropic.ModelClaudeSonnet5)), "model to use (e.g. claude-opus-5, claude-sonnet-5, claude-haiku-4-5)")
	fs.StringVar(model, "m", *model, "shorthand for -model")
	effort := fs.String("effort", envOr("QUICKCLAUDE_EFFORT", "low"), "reasoning effort: low, medium, high, xhigh, max")
	fs.StringVar(effort, "e", *effort, "shorthand for -effort")
	maxTokens := fs.Int64("max-tokens", envOrInt("QUICKCLAUDE_MAX_TOKENS", 1024), "maximum tokens in the response")
	system := fs.String("system", "", "extra instructions appended to the system prompt")
	noStream := fs.Bool("no-stream", false, "wait for the full response instead of streaming it")
	showVersion := fs.Bool("version", false, "print the version and exit")

	fs.Usage = func() { printUsage(stderr) }

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	if *showVersion {
		fmt.Fprintf(stdout, "quickclaude %s\n", version)
		return 0
	}

	question := strings.Join(fs.Args(), " ")

	var piped string
	if stdinHasData(stdin) {
		b, err := io.ReadAll(stdin)
		if err != nil {
			fmt.Fprintf(stderr, "qc: reading stdin: %v\n", err)
			return 1
		}
		piped = strings.TrimSpace(string(b))
	}

	if question == "" && piped == "" {
		printUsage(stderr)
		return 2
	}

	prompt := buildPrompt(question, piped)

	client := anthropic.NewClient()

	params := anthropic.MessageNewParams{
		Model:     anthropic.Model(*model),
		MaxTokens: *maxTokens,
		System:    []anthropic.TextBlockParam{{Text: systemPrompt(*system)}},
		Messages:  []anthropic.MessageParam{anthropic.NewUserMessage(anthropic.NewTextBlock(prompt))},
	}
	if *effort != "" {
		params.OutputConfig = anthropic.OutputConfigParam{
			Effort: anthropic.OutputConfigEffort(*effort),
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	if *noStream {
		return doNonStreaming(ctx, client, params, stdout, stderr)
	}
	return doStreaming(ctx, client, params, stdout, stderr)
}

func doStreaming(ctx context.Context, client anthropic.Client, params anthropic.MessageNewParams, stdout, stderr io.Writer) int {
	stream := client.Messages.NewStreaming(ctx, params)
	w := bufio.NewWriter(stdout)
	defer w.Flush()

	wroteAny := false
	for stream.Next() {
		event := stream.Current()
		if delta, ok := event.AsAny().(anthropic.ContentBlockDeltaEvent); ok {
			if text, ok := delta.Delta.AsAny().(anthropic.TextDelta); ok {
				w.WriteString(text.Text)
				w.Flush()
				wroteAny = true
			}
		}
	}
	if wroteAny {
		w.WriteString("\n")
		w.Flush()
	}

	if err := stream.Err(); err != nil {
		return reportError(err, stderr)
	}
	return 0
}

func doNonStreaming(ctx context.Context, client anthropic.Client, params anthropic.MessageNewParams, stdout, stderr io.Writer) int {
	msg, err := client.Messages.New(ctx, params)
	if err != nil {
		return reportError(err, stderr)
	}
	for _, block := range msg.Content {
		if text, ok := block.AsAny().(anthropic.TextBlock); ok {
			fmt.Fprintln(stdout, text.Text)
		}
	}
	return 0
}

func reportError(err error, stderr io.Writer) int {
	var apiErr *anthropic.Error
	if errors.As(err, &apiErr) {
		switch apiErr.StatusCode {
		case 401:
			fmt.Fprintln(stderr, "qc: authentication failed — set ANTHROPIC_API_KEY, or run `ant auth login`")
		case 429:
			fmt.Fprintln(stderr, "qc: rate limited — try again in a moment")
		default:
			fmt.Fprintf(stderr, "qc: API error (%d): %v\n", apiErr.StatusCode, err)
		}
		return 1
	}
	fmt.Fprintf(stderr, "qc: %v\n", err)
	return 1
}

func buildPrompt(question, piped string) string {
	if piped == "" {
		return question
	}
	if question == "" {
		return piped
	}
	return fmt.Sprintf("Context:\n```\n%s\n```\n\nQuestion: %s", piped, question)
}

func systemPrompt(extra string) string {
	var sb strings.Builder
	sb.WriteString("You are a fast, precise command-line assistant. The user is asking a quick, ")
	sb.WriteString("one-off question about how to do something on the command line — treat this as an ")
	sb.WriteString("interactive terminal session, not a coding task.\n\n")
	sb.WriteString("Answer directly. Lead with the command(s) needed, in a fenced code block so they're easy ")
	sb.WriteString("to copy. Add at most one or two sentences of explanation only if the command isn't ")
	sb.WriteString("self-evident. Skip preamble like \"Here's how to...\". If there are multiple reasonable ")
	sb.WriteString("ways to do it, give the best one and mention an alternative in a single line only if it ")
	sb.WriteString("matters (e.g. GNU vs BSD tools). If the request is ambiguous or destructive, say so briefly ")
	sb.WriteString("before giving the command.\n\n")
	fmt.Fprintf(&sb, "Environment: %s", runtime.GOOS)
	if shell := os.Getenv("SHELL"); shell != "" {
		fmt.Fprintf(&sb, ", shell %s", shell)
	}
	sb.WriteString(".\n")
	if extra != "" {
		sb.WriteString("\n")
		sb.WriteString(extra)
	}
	return sb.String()
}

// stdinHasData reports whether stdin is redirected from a file or pipe
// (as opposed to an interactive terminal), meaning there's context to read.
func stdinHasData(r io.Reader) bool {
	f, ok := r.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeCharDevice == 0
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func envOrInt(key string, fallback int64) int64 {
	v := os.Getenv(key)
	if v == "" {
		return fallback
	}
	var n int64
	if _, err := fmt.Sscanf(v, "%d", &n); err != nil || n <= 0 {
		return fallback
	}
	return n
}

func printUsage(w io.Writer) {
	fmt.Fprint(w, `qc — quick, one-shot questions to Claude from the command line

Usage:
  qc <question>
  qc "how do I find files modified in the last 24 hours"
  some_command 2>&1 | qc why did this fail

Flags:
  -m, -model string    model to use (default "claude-sonnet-5")
  -e, -effort string   reasoning effort: low, medium, high, xhigh, max (default "low")
  -max-tokens int      maximum tokens in the response (default 1024)
  -system string       extra instructions appended to the system prompt
  -no-stream           wait for the full response instead of streaming it
  -version             print the version and exit

Environment:
  ANTHROPIC_API_KEY     API key (or run "ant auth login")
  QUICKCLAUDE_MODEL     default model
  QUICKCLAUDE_EFFORT    default effort
  QUICKCLAUDE_MAX_TOKENS default max tokens
`)
}
