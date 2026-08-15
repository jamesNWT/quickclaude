// Command quickclaude (qc) asks Claude a quick, one-shot question from the
// command line — typically "how do I do X on the command line".
package main

import (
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
	"github.com/charmbracelet/lipgloss"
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
		bold := lipgloss.NewRenderer(stdout).NewStyle().Bold(true)
		fmt.Fprintf(stdout, "%s %s\n", bold.Render("quickclaude"), version)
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
	renderer := newBlockRenderer(stdout)

	for stream.Next() {
		event := stream.Current()
		if delta, ok := event.AsAny().(anthropic.ContentBlockDeltaEvent); ok {
			if text, ok := delta.Delta.AsAny().(anthropic.TextDelta); ok {
				renderer.Feed(text.Text)
			}
		}
	}
	renderer.Close()
	if renderer.wroteAny {
		fmt.Fprintln(stdout)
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
	renderer := newBlockRenderer(stdout)
	for _, block := range msg.Content {
		if text, ok := block.AsAny().(anthropic.TextBlock); ok {
			renderer.Feed(text.Text)
		}
	}
	renderer.Close()
	return 0
}

// blockRenderer streams answer text to w line by line, rendering fenced code
// blocks (```...```) as a bordered box once their closing fence is seen. Text
// outside code fences is still written line-by-line as it arrives, so the
// streaming feel is preserved for everything but the fenced snippet itself.
type blockRenderer struct {
	w         io.Writer
	boxStyle  lipgloss.Style
	pending   string
	inCode    bool
	codeLines []string
	wroteAny  bool
}

func newBlockRenderer(w io.Writer) *blockRenderer {
	return &blockRenderer{
		w: w,
		boxStyle: lipgloss.NewRenderer(w).NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(lipgloss.Color("244")).
			Padding(0, 1),
	}
}

func (b *blockRenderer) Feed(chunk string) {
	b.pending += chunk
	for {
		idx := strings.IndexByte(b.pending, '\n')
		if idx < 0 {
			break
		}
		line := b.pending[:idx]
		b.pending = b.pending[idx+1:]
		b.handleLine(line)
	}
}

func (b *blockRenderer) handleLine(line string) {
	if strings.HasPrefix(strings.TrimSpace(line), "```") {
		if !b.inCode {
			b.inCode = true
			b.codeLines = nil
		} else {
			b.inCode = false
			b.flushCodeBox()
		}
		return
	}
	if b.inCode {
		b.codeLines = append(b.codeLines, line)
		return
	}
	fmt.Fprintln(b.w, line)
	b.wroteAny = true
}

func (b *blockRenderer) flushCodeBox() {
	fmt.Fprintln(b.w, b.boxStyle.Render(strings.Join(b.codeLines, "\n")))
	b.wroteAny = true
}

// Close flushes any trailing partial line left in the buffer once the stream
// ends. An unterminated code fence (no closing ```) is printed as plain text
// rather than boxed, since we can't know the block is finished.
func (b *blockRenderer) Close() {
	if b.pending == "" {
		return
	}
	if b.inCode {
		b.codeLines = append(b.codeLines, b.pending)
		for i, l := range b.codeLines {
			if i > 0 {
				fmt.Fprintln(b.w)
			}
			fmt.Fprint(b.w, l)
		}
	} else {
		fmt.Fprint(b.w, b.pending)
	}
	b.wroteAny = true
	b.pending = ""
}

func reportError(err error, stderr io.Writer) int {
	prefix := lipgloss.NewRenderer(stderr).NewStyle().Bold(true).Foreground(lipgloss.Color("9")).Render("qc:")

	var apiErr *anthropic.Error
	if errors.As(err, &apiErr) {
		switch apiErr.StatusCode {
		case 401:
			fmt.Fprintf(stderr, "%s authentication failed — set ANTHROPIC_API_KEY, or run `ant auth login`\n", prefix)
		case 429:
			fmt.Fprintf(stderr, "%s rate limited — try again in a moment\n", prefix)
		default:
			fmt.Fprintf(stderr, "%s API error (%d): %v\n", prefix, apiErr.StatusCode, err)
		}
		return 1
	}
	fmt.Fprintf(stderr, "%s %v\n", prefix, err)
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
	r := lipgloss.NewRenderer(w)
	heading := r.NewStyle().Bold(true).Foreground(lipgloss.Color("6"))
	flag := r.NewStyle().Foreground(lipgloss.Color("14"))

	fmt.Fprintf(w, "%s — quick, one-shot questions to Claude from the command line\n\n", heading.Render("qc"))
	fmt.Fprintf(w, "%s\n", heading.Render("Usage:"))
	fmt.Fprint(w, `  qc <question>
  qc "how do I find files modified in the last 24 hours"
  some_command 2>&1 | qc why did this fail

`)
	fmt.Fprintf(w, "%s\n", heading.Render("Flags:"))
	fmt.Fprintf(w, "  %s    model to use (default \"claude-sonnet-5\")\n", flag.Render("-m, -model string"))
	fmt.Fprintf(w, "  %s   reasoning effort: low, medium, high, xhigh, max (default \"low\")\n", flag.Render("-e, -effort string"))
	fmt.Fprintf(w, "  %s      maximum tokens in the response (default 1024)\n", flag.Render("-max-tokens int"))
	fmt.Fprintf(w, "  %s       extra instructions appended to the system prompt\n", flag.Render("-system string"))
	fmt.Fprintf(w, "  %s           wait for the full response instead of streaming it\n", flag.Render("-no-stream"))
	fmt.Fprintf(w, "  %s             print the version and exit\n\n", flag.Render("-version"))
	fmt.Fprintf(w, "%s\n", heading.Render("Environment:"))
	fmt.Fprint(w, `  ANTHROPIC_API_KEY     API key (or run "ant auth login")
  QUICKCLAUDE_MODEL     default model
  QUICKCLAUDE_EFFORT    default effort
  QUICKCLAUDE_MAX_TOKENS default max tokens
`)
}
