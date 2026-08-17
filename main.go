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
	os.Exit(int(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)))
}

// exitCode is the status qc exits with. Everything below run reports failure
// by returning an error, in the usual Go shape; run is the single place that
// decides what a given error means for the process's status, and the only
// function that deals in codes at all.
type exitCode int

const (
	exitOK    exitCode = 0
	exitError exitCode = 1
	exitUsage exitCode = 2 // bad flags, or nothing to ask about
)

// fail reports err and returns the status qc should exit with. The one error
// it stays quiet about is a -run command that exited non-zero: that command
// has already printed whatever it wanted to, so qc adds no commentary and
// simply inherits its status.
func fail(err error, stderr io.Writer) exitCode {
	var cmdErr *commandExitError
	if errors.As(err, &cmdErr) {
		return exitCode(cmdErr.status)
	}
	reportError(err, stderr)
	return exitError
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

	// qc does all of its own reporting below: left to itself, flag writes an
	// unprefixed message and then dumps the entire usage text after it, so
	// the one line explaining the mistake scrolls away above two screens of
	// flag list. Discarding flag's output and neutering its Usage hook puts
	// both the message and the decision to show usage back in our hands.
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}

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

	if err := fs.Parse(args); err != nil {
		// -h is a request for the usage text, not a mistake to report.
		if errors.Is(err, flag.ErrHelp) {
			printUsage(stderr)
			return cliConfig{}, err
		}
		reportError(err, stderr)
		// A question that merely starts with a dash isn't really a bad flag,
		// so it gets the fix for that instead of a pointer to the flag list.
		if strings.Contains(err.Error(), "flag provided but not defined") {
			reportHint("if your question starts with a dash, put -- before it, e.g. `qc -- -1 rated compression tools`", stderr)
		} else {
			reportHint("run `qc -h` to see the available flags", stderr)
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

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) exitCode {
	cfg, err := parseFlags(args, stderr)
	if err != nil {
		// parseFlags has already reported the problem (or, for -h, printed
		// the usage the user asked for).
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitUsage
	}

	if cfg.showVersion {
		printVersion(stdout, version)
		return exitOK
	}

	var piped string
	if stdinHasData(stdin) {
		b, err := io.ReadAll(stdin)
		if err != nil {
			return fail(fmt.Errorf("reading stdin: %w", err), stderr)
		}
		piped = strings.TrimSpace(string(b))
	}

	if cfg.question == "" && piped == "" {
		printUsage(stderr)
		return exitUsage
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

	var sp *spinner
	if !cfg.noStream && stderrIsTerminal(stderr) {
		sp = newSpinner(stderr)
		sp.start()
		renderer.pause = sp.pause
		renderer.resume = sp.resume
	}
	onText := renderer.Feed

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
		return fail(apiErr, stderr)
	}

	// -copy and -run are independent and combinable: copy happens first
	// (silently, to the clipboard), then -run separately shows the command
	// and asks to run it. Wanting both isn't a conflict — e.g. copy it for
	// pasting elsewhere while also running it here now. A failed copy doesn't
	// cancel the run: each is reported on its own, and the later failure
	// decides the exit status.
	code := exitOK
	if cfg.copyCmd {
		if err := doCopy(renderer.blocks, stdout); err != nil {
			code = fail(err, stderr)
		}
	}
	if cfg.runCmd {
		if err := doRun(renderer.blocks, stdout); err != nil {
			code = fail(err, stderr)
		}
	}
	return code
}

// doCopy copies the first fenced command block to the clipboard. If the
// answer contained more than one, only the first is copied — callers are
// told how many were left out so they know to grab the rest by hand.
func doCopy(blocks []string, stdout io.Writer) error {
	if len(blocks) == 0 {
		return errors.New("no command block found to copy")
	}
	if err := clipboard.WriteAll(blocks[0]); err != nil {
		return fmt.Errorf("copying to the clipboard: %w", err)
	}
	msg := "Copied the first command to the clipboard."
	if len(blocks) > 1 {
		msg += fmt.Sprintf(" (%d more command(s) shown above were not copied.)", len(blocks)-1)
	}
	fmt.Fprintln(stdout, msg)
	return nil
}

// doRun shows the first fenced command block, asks for [y/N] confirmation on
// the controlling terminal (bypassing stdin, which may already be consumed
// as piped context), and runs it through the user's shell if confirmed. Like
// doCopy, only the first command block is ever offered.
func doRun(blocks []string, stdout io.Writer) error {
	if len(blocks) == 0 {
		return errors.New("no command block found to run")
	}
	cmdText := blocks[0]

	// Opened before anything is printed: a prompt nobody can answer is worse
	// than no prompt at all, and the command itself is already visible in the
	// answer above regardless.
	tty, err := os.Open("/dev/tty")
	if err != nil {
		return errors.New("no interactive terminal available to confirm — skipping execution")
	}
	defer tty.Close()

	fmt.Fprintln(stdout, "Run:")
	for _, l := range strings.Split(cmdText, "\n") {
		fmt.Fprintf(stdout, "  %s\n", l)
	}
	if len(blocks) > 1 {
		fmt.Fprintf(stdout, "(%d more command(s) shown above will not be run — only the first is offered)\n", len(blocks)-1)
	}
	fmt.Fprint(stdout, "Proceed? [y/N] ")

	answer, _ := bufio.NewReader(tty).ReadString('\n')
	if answer = strings.ToLower(strings.TrimSpace(answer)); answer != "y" && answer != "yes" {
		fmt.Fprintln(stdout, "Not run.")
		return nil
	}

	shell := envOr("SHELL", "/bin/sh")
	cmd := exec.Command(shell, "-c", cmdText)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		// A negative ExitCode means the command was killed by a signal and so
		// has no status of its own for qc to adopt; that's reported like any
		// other failure to run it.
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() >= 0 {
			return &commandExitError{status: exitErr.ExitCode()}
		}
		return fmt.Errorf("running the command: %w", err)
	}
	return nil
}

// commandExitError reports that a -run command was launched successfully but
// exited non-zero. It carries that status so qc can exit with it too, and
// exists mainly to distinguish "the command failed" — which the command has
// already said in its own words — from "qc failed to run it", which qc has to
// say itself. See fail.
type commandExitError struct {
	status int
}

func (e *commandExitError) Error() string {
	return fmt.Sprintf("command exited with status %d", e.status)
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
