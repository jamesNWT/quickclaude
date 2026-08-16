// Command quickclaude (qc) asks Claude a quick, one-shot question from the
// command line — typically "how do I do X on the command line".
package main

import (
	"bufio"
	"context"
	_ "embed"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/atotto/clipboard"
	"github.com/charmbracelet/lipgloss"
)

const version = "0.1.0"

//go:embed systemprompt.txt
var baseSystemPrompt string

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

// cliConfig holds the parsed form of qc's flags and positional question
// text, decoupled from flag.FlagSet so it can be constructed and asserted on
// directly in tests without touching the network.
type cliConfig struct {
	model       string
	effort      string
	maxTokens   int64
	system      string
	noStream    bool
	copyCmd     bool
	runCmd      bool
	showVersion bool
	question    string
}

// parseFlags parses args into a cliConfig. Flags must precede the question;
// flag.Parse (used under the hood) stops consuming flags at the first token
// that isn't a recognized flag, so a question can freely contain dash-led
// words (e.g. "how do I use -exec with find") as long as it doesn't *start*
// with one — a leading-dash question needs a literal "--" before it.
func parseFlags(args []string, stderr io.Writer) (cliConfig, error) {
	fs := flag.NewFlagSet("qc", flag.ContinueOnError)
	fs.SetOutput(stderr)

	model := fs.String("model", envOr("QUICKCLAUDE_MODEL", string(anthropic.ModelClaudeSonnet5)), "model to use (e.g. claude-opus-5, claude-sonnet-5, claude-haiku-4-5)")
	fs.StringVar(model, "m", *model, "shorthand for -model")
	effort := fs.String("effort", envOr("QUICKCLAUDE_EFFORT", "low"), "reasoning effort: low, medium, high, xhigh, max")
	fs.StringVar(effort, "e", *effort, "shorthand for -effort")
	maxTokens := fs.Int64("max-tokens", envOrInt("QUICKCLAUDE_MAX_TOKENS", 1024), "maximum tokens in the response")
	system := fs.String("system", "", "extra instructions appended to the system prompt")
	noStream := fs.Bool("no-stream", false, "wait for the full response instead of streaming it")
	copyCmd := fs.Bool("copy", false, "copy the first command block in the answer to the clipboard (off by default; only the first command is copied if the answer has several). Combinable with -run: the command is copied, then you're still asked whether to run it.")
	runCmd := fs.Bool("run", false, "show the first command block in the answer and ask [y/N] before running it (only the first command is offered if the answer has several)")
	showVersion := fs.Bool("version", false, "print the version and exit")

	fs.Usage = func() { printUsage(stderr) }

	if err := fs.Parse(args); err != nil {
		if !errors.Is(err, flag.ErrHelp) && strings.Contains(err.Error(), "flag provided but not defined") {
			fmt.Fprintln(stderr, "qc: if your question starts with a dash, put -- before it, e.g. `qc -- -1 rated compression tools`")
		}
		return cliConfig{}, err
	}

	return cliConfig{
		model:       *model,
		effort:      *effort,
		maxTokens:   *maxTokens,
		system:      *system,
		noStream:    *noStream,
		copyCmd:     *copyCmd,
		runCmd:      *runCmd,
		showVersion: *showVersion,
		question:    strings.Join(fs.Args(), " "),
	}, nil
}

// buildParams constructs the Messages API request from a parsed cliConfig
// and the final prompt text, so the mapping from flags to request fields
// (model, max tokens, effort, system prompt) can be tested without a client.
func buildParams(cfg cliConfig, prompt string) anthropic.MessageNewParams {
	params := anthropic.MessageNewParams{
		Model:     anthropic.Model(cfg.model),
		MaxTokens: cfg.maxTokens,
		System:    []anthropic.TextBlockParam{{Text: systemPrompt(cfg.system)}},
		Messages:  []anthropic.MessageParam{anthropic.NewUserMessage(anthropic.NewTextBlock(prompt))},
	}
	if cfg.effort != "" {
		params.OutputConfig = anthropic.OutputConfigParam{
			Effort: anthropic.OutputConfigEffort(cfg.effort),
		}
	}
	return params
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	cfg, err := parseFlags(args, stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	if cfg.showVersion {
		bold := lipgloss.NewRenderer(stdout).NewStyle().Bold(true)
		fmt.Fprintf(stdout, "%s %s\n", bold.Render("quickclaude"), version)
		return 0
	}

	var piped string
	if stdinHasData(stdin) {
		b, err := io.ReadAll(stdin)
		if err != nil {
			fmt.Fprintf(stderr, "qc: reading stdin: %v\n", err)
			return 1
		}
		piped = strings.TrimSpace(string(b))
	}

	if cfg.question == "" && piped == "" {
		printUsage(stderr)
		return 2
	}

	prompt := buildPrompt(cfg.question, piped)

	client := anthropic.NewClient()
	params := buildParams(cfg, prompt)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	var status int
	var renderer *blockRenderer
	if cfg.noStream {
		status, renderer = doNonStreaming(ctx, client, params, stdout, stderr)
	} else {
		status, renderer = doStreaming(ctx, client, params, stdout, stderr)
	}
	if status != 0 {
		return status
	}

	// -copy and -run are independent and combinable: copy happens first
	// (silently, to the clipboard), then -run separately shows the command
	// and asks to run it. Wanting both isn't a conflict — e.g. copy it for
	// pasting elsewhere while also running it here now.
	if cfg.copyCmd {
		if c := doCopy(renderer.blocks, stdout, stderr); c != 0 {
			status = c
		}
	}
	if cfg.runCmd {
		if r := doRun(renderer.blocks, stdout, stderr); r != 0 {
			status = r
		}
	}
	return status
}

func doStreaming(ctx context.Context, client anthropic.Client, params anthropic.MessageNewParams, stdout, stderr io.Writer) (int, *blockRenderer) {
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
		return reportError(err, stderr), renderer
	}
	return 0, renderer
}

func doNonStreaming(ctx context.Context, client anthropic.Client, params anthropic.MessageNewParams, stdout, stderr io.Writer) (int, *blockRenderer) {
	msg, err := client.Messages.New(ctx, params)
	if err != nil {
		return reportError(err, stderr), nil
	}
	renderer := newBlockRenderer(stdout)
	for _, block := range msg.Content {
		if text, ok := block.AsAny().(anthropic.TextBlock); ok {
			renderer.Feed(text.Text)
		}
	}
	renderer.Close()
	return 0, renderer
}

// doCopy copies the first fenced command block to the clipboard. If the
// answer contained more than one, only the first is copied — callers are
// told how many were left out so they know to grab the rest by hand.
func doCopy(blocks []string, stdout, stderr io.Writer) int {
	if len(blocks) == 0 {
		fmt.Fprintln(stderr, "qc: no command block found to copy")
		return 1
	}
	if err := clipboard.WriteAll(blocks[0]); err != nil {
		fmt.Fprintf(stderr, "qc: couldn't copy to clipboard: %v\n", err)
		return 1
	}
	msg := "Copied the first command to the clipboard."
	if len(blocks) > 1 {
		msg += fmt.Sprintf(" (%d more command(s) shown above were not copied.)", len(blocks)-1)
	}
	fmt.Fprintln(stdout, msg)
	return 0
}

// doRun shows the first fenced command block, asks for [y/N] confirmation on
// the controlling terminal (bypassing stdin, which may already be consumed
// as piped context), and runs it through the user's shell if confirmed. Like
// doCopy, only the first command block is ever offered.
func doRun(blocks []string, stdout, stderr io.Writer) int {
	if len(blocks) == 0 {
		fmt.Fprintln(stderr, "qc: no command block found to run")
		return 1
	}
	cmdText := blocks[0]

	fmt.Fprintln(stdout, "Run:")
	for _, l := range strings.Split(cmdText, "\n") {
		fmt.Fprintf(stdout, "  %s\n", l)
	}
	if len(blocks) > 1 {
		fmt.Fprintf(stdout, "(%d more command(s) shown above will not be run — only the first is offered)\n", len(blocks)-1)
	}
	fmt.Fprint(stdout, "Proceed? [y/N] ")

	tty, err := os.Open("/dev/tty")
	if err != nil {
		fmt.Fprintln(stderr, "qc: no interactive terminal available to confirm — skipping execution")
		return 1
	}
	defer tty.Close()

	answer, _ := bufio.NewReader(tty).ReadString('\n')
	if answer = strings.ToLower(strings.TrimSpace(answer)); answer != "y" && answer != "yes" {
		fmt.Fprintln(stdout, "Not run.")
		return 0
	}

	shell := envOr("SHELL", "/bin/sh")
	cmd := exec.Command(shell, "-c", cmdText)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return exitErr.ExitCode()
		}
		fmt.Fprintf(stderr, "qc: %v\n", err)
		return 1
	}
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
	blocks    []string // completed fenced code blocks, in order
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
	content := strings.Join(b.codeLines, "\n")
	b.blocks = append(b.blocks, content)
	fmt.Fprintln(b.w, b.boxStyle.Render(content))
	b.wroteAny = true
}

// Close flushes any trailing partial line left in the buffer once the stream
// ends. The model's final chunk is often the closing ``` with no newline
// after it, so that leftover fragment is still checked for a fence marker —
// otherwise a well-formed block would wrongly fall through to the
// unterminated-fence case below. A code fence that truly never closes is
// printed as plain text rather than boxed, since we can't know the block is
// finished.
func (b *blockRenderer) Close() {
	if b.pending == "" {
		return
	}
	line := b.pending
	b.pending = ""

	if strings.HasPrefix(strings.TrimSpace(line), "```") {
		if b.inCode {
			b.inCode = false
			b.flushCodeBox()
		} else {
			b.inCode = true
			b.codeLines = nil
		}
		return
	}

	if b.inCode {
		b.codeLines = append(b.codeLines, line)
		for i, l := range b.codeLines {
			if i > 0 {
				fmt.Fprintln(b.w)
			}
			fmt.Fprint(b.w, l)
		}
		b.wroteAny = true
		return
	}

	fmt.Fprint(b.w, line)
	b.wroteAny = true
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
	sb.WriteString(strings.TrimSpace(baseSystemPrompt))
	sb.WriteString("\n\n")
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
  qc -- -1 rated compression tools    (use -- if the question itself starts with a dash)

`)
	fmt.Fprintf(w, "%s\n", heading.Render("Flags:"))
	fmt.Fprintf(w, "  %s    model to use (default \"claude-sonnet-5\")\n", flag.Render("-m, -model string"))
	fmt.Fprintf(w, "  %s   reasoning effort: low, medium, high, xhigh, max (default \"low\")\n", flag.Render("-e, -effort string"))
	fmt.Fprintf(w, "  %s      maximum tokens in the response (default 1024)\n", flag.Render("-max-tokens int"))
	fmt.Fprintf(w, "  %s       extra instructions appended to the system prompt\n", flag.Render("-system string"))
	fmt.Fprintf(w, "  %s           wait for the full response instead of streaming it\n", flag.Render("-no-stream"))
	fmt.Fprintf(w, "  %s                copy the first command block to the clipboard (off by default; first command only)\n", flag.Render("-copy"))
	fmt.Fprintf(w, "  %s                 show the first command block and ask [y/N] before running it (first command only)\n", flag.Render("-run"))
	fmt.Fprintf(w, "  %s             print the version and exit\n\n", flag.Render("-version"))
	fmt.Fprintf(w, "%s\n", heading.Render("Environment:"))
	fmt.Fprint(w, `  ANTHROPIC_API_KEY     API key (or run "ant auth login")
  QUICKCLAUDE_MODEL     default model
  QUICKCLAUDE_EFFORT    default effort
  QUICKCLAUDE_MAX_TOKENS default max tokens
`)
}
