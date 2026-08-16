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

	"github.com/atotto/clipboard"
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

	model := fs.String("model", envOr("QUICKCLAUDE_MODEL", defaultModel), "model to use (e.g. claude-opus-5, claude-sonnet-5, claude-haiku-4-5)")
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

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	cfg, err := parseFlags(args, stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	if cfg.showVersion {
		printVersion(stdout, version)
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

	req := AnswerRequest{
		Model:     cfg.model,
		Effort:    cfg.effort,
		MaxTokens: cfg.maxTokens,
		System:    systemPrompt(cfg.system),
		Prompt:    buildPrompt(cfg.question, piped),
	}

	var client LLMClient = newClaudeClient()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	renderer := newBlockRenderer(stdout)
	onText := renderer.Feed

	var sp *spinner
	if !cfg.noStream && stderrIsTerminal(stderr) {
		sp = newSpinner(stderr)
		sp.start()
		first := true
		onText = func(chunk string) {
			if first {
				sp.stop()
				first = false
			}
			renderer.Feed(chunk)
		}
	}

	var apiErr error
	if cfg.noStream {
		var text string
		text, apiErr = client.Answer(ctx, req)
		if apiErr == nil {
			renderer.Feed(text)
		}
	} else {
		apiErr = client.StreamAnswer(ctx, req, onText)
		if sp != nil {
			sp.stop() // idempotent; covers the zero-output case (e.g. an immediate error)
		}
	}
	renderer.Close()

	if apiErr != nil {
		return reportError(apiErr, stderr)
	}

	// -copy and -run are independent and combinable: copy happens first
	// (silently, to the clipboard), then -run separately shows the command
	// and asks to run it. Wanting both isn't a conflict — e.g. copy it for
	// pasting elsewhere while also running it here now.
	status := 0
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
