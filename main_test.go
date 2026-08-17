package main

import (
	"bytes"
	"errors"
	"flag"
	"io"
	"strings"
	"testing"
)

func TestBuildPrompt(t *testing.T) {
	cases := []struct {
		name           string
		question, pipe string
		want           string
	}{
		{"question only", "how do I list files", "", "how do I list files"},
		{"pipe only", "", "some error", "some error"},
		{
			"both",
			"why did this fail",
			"boom",
			"Context:\n```\nboom\n```\n\nQuestion: why did this fail",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := buildPrompt(c.question, c.pipe); got != c.want {
				t.Errorf("buildPrompt(%q, %q) = %q, want %q", c.question, c.pipe, got, c.want)
			}
		})
	}
}

func TestEnvOr(t *testing.T) {
	t.Setenv("QC_TEST_VAR", "")
	if got := envOr("QC_TEST_VAR", "fallback"); got != "fallback" {
		t.Errorf("envOr with empty var = %q, want fallback", got)
	}
	t.Setenv("QC_TEST_VAR", "set")
	if got := envOr("QC_TEST_VAR", "fallback"); got != "set" {
		t.Errorf("envOr with set var = %q, want set", got)
	}
}

func TestEnvOrInt(t *testing.T) {
	t.Setenv("QC_TEST_INT", "")
	if got := envOrInt("QC_TEST_INT", 42); got != 42 {
		t.Errorf("envOrInt with empty var = %d, want 42", got)
	}
	t.Setenv("QC_TEST_INT", "2048")
	if got := envOrInt("QC_TEST_INT", 42); got != 2048 {
		t.Errorf("envOrInt with set var = %d, want 2048", got)
	}
	t.Setenv("QC_TEST_INT", "not-a-number")
	if got := envOrInt("QC_TEST_INT", 42); got != 42 {
		t.Errorf("envOrInt with garbage var = %d, want fallback 42", got)
	}
}

func TestParseFlagsQuestionExtraction(t *testing.T) {
	cases := []struct {
		name         string
		args         []string
		wantQuestion string
	}{
		{"plain question, no flags", []string{"how", "do", "I", "list", "files"}, "how do I list files"},
		{"flag before question, long form", []string{"-model", "claude-opus-5", "how", "do", "I", "list", "files"}, "how do I list files"},
		{"flag before question, short form", []string{"-m", "claude-opus-5", "how", "do", "I", "list", "files"}, "how do I list files"},
		{"multiple flags before question", []string{"-e", "high", "-copy", "-run", "how", "do", "I", "list", "files"}, "how do I list files"},
		{"dash word embedded mid-question is not a flag", []string{"how", "do", "I", "use", "-exec", "with", "find"}, "how do I use -exec with find"},
		{"-- escapes a leading-dash question", []string{"-copy", "--", "-1", "rated", "compression", "tools"}, "-1 rated compression tools"},
		{"only flags, no question (piped-context use case)", []string{"-copy"}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var stderr bytes.Buffer
			cfg, err := parseFlags(c.args, &stderr)
			if err != nil {
				t.Fatalf("parseFlags(%v) returned error: %v (stderr: %s)", c.args, err, stderr.String())
			}
			if cfg.question != c.wantQuestion {
				t.Errorf("parseFlags(%v).question = %q, want %q", c.args, cfg.question, c.wantQuestion)
			}
		})
	}
}

func TestParseFlagsAllValues(t *testing.T) {
	args := []string{
		"-model", "claude-opus-5",
		"-effort", "high",
		"-max-tokens", "2048",
		"-system", "extra instructions",
		"-no-stream",
		"-copy",
		"-run",
		"how", "do", "I", "list", "files",
	}
	cfg, err := parseFlags(args, io.Discard)
	if err != nil {
		t.Fatalf("parseFlags returned error: %v", err)
	}
	want := cliConfig{
		model:     "claude-opus-5",
		effort:    "high",
		maxTokens: 2048,
		system:    "extra instructions",
		noStream:  true,
		copyCmd:   true,
		runCmd:    true,
		question:  "how do I list files",
	}
	if cfg != want {
		t.Errorf("parseFlags(%v) = %+v, want %+v", args, cfg, want)
	}
}

func TestParseFlagsShorthandAndLongformAlias(t *testing.T) {
	// -m and -model write through the same underlying flag; the one that
	// appears later in args wins, since flag.Parse applies them in order.
	cfg, err := parseFlags([]string{"-model", "claude-opus-5", "-m", "claude-haiku-4-5", "question"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.model != "claude-haiku-4-5" {
		t.Errorf("expected the later flag occurrence to win, got model=%q", cfg.model)
	}
}

func TestParseFlagsEnvDefaults(t *testing.T) {
	t.Setenv("QUICKCLAUDE_MODEL", "claude-haiku-4-5")
	t.Setenv("QUICKCLAUDE_EFFORT", "xhigh")
	t.Setenv("QUICKCLAUDE_MAX_TOKENS", "4096")

	cfg, err := parseFlags([]string{"question"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.model != "claude-haiku-4-5" || cfg.effort != "xhigh" || cfg.maxTokens != 4096 {
		t.Errorf("env defaults not applied, got %+v", cfg)
	}
}

func TestParseFlagsCopyAndRunAreCombinable(t *testing.T) {
	cfg, err := parseFlags([]string{"-copy", "-run", "how", "do", "I", "list", "files"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.copyCmd || !cfg.runCmd {
		t.Errorf("expected -copy and -run to both be settable together, got copyCmd=%v runCmd=%v", cfg.copyCmd, cfg.runCmd)
	}
}

func TestParseFlagsLeadingDashQuestionWithoutSeparatorErrors(t *testing.T) {
	var stderr bytes.Buffer
	_, err := parseFlags([]string{"-1", "rated", "compression", "tools"}, &stderr)
	if err == nil {
		t.Fatal("expected an error when the question starts with an unrecognized flag-like token and no --")
	}
	if !strings.Contains(stderr.String(), "put -- before it") {
		t.Errorf("expected a hint about -- in stderr, got: %q", stderr.String())
	}
}

func TestParseFlagsVersionShortCircuitsQuestion(t *testing.T) {
	cfg, err := parseFlags([]string{"-version"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.showVersion {
		t.Error("expected showVersion to be true")
	}
	if cfg.question != "" {
		t.Errorf("expected an empty question alongside -version, got %q", cfg.question)
	}
}

func TestParseFlagsHelpReturnsErrHelp(t *testing.T) {
	_, err := parseFlags([]string{"-h"}, io.Discard)
	if !errors.Is(err, flag.ErrHelp) {
		t.Errorf("expected flag.ErrHelp, got %v", err)
	}
}

func TestDoCopyWithNoBlocksReturnsError(t *testing.T) {
	var stdout bytes.Buffer
	err := doCopy(nil, &stdout)
	if err == nil {
		t.Fatal("expected an error when there is no command block to copy")
	}
	if stdout.Len() != 0 {
		t.Errorf("expected nothing on stdout, got %q", stdout.String())
	}
}

func TestDoRunWithNoBlocksReturnsError(t *testing.T) {
	var stdout bytes.Buffer
	err := doRun(nil, &stdout)
	if err == nil {
		t.Fatal("expected an error when there is no command block to run")
	}
	if stdout.Len() != 0 {
		t.Errorf("expected no confirmation prompt on stdout, got %q", stdout.String())
	}
}

func TestFailReportsOrdinaryErrorsAsExitError(t *testing.T) {
	var stderr bytes.Buffer
	if got := fail(errors.New("something broke"), &stderr); got != exitError {
		t.Errorf("fail returned %d, want exitError (%d)", got, exitError)
	}
	if !strings.Contains(stderr.String(), "something broke") {
		t.Errorf("expected the error message on stderr, got %q", stderr.String())
	}
	if !strings.Contains(stderr.String(), "qc:") {
		t.Errorf("expected the qc: prefix on stderr, got %q", stderr.String())
	}
}

func TestFailAdoptsCommandExitStatusSilently(t *testing.T) {
	// A -run command that exited non-zero has already printed its own
	// diagnostics, so qc inherits its status without adding a line of its own.
	var stderr bytes.Buffer
	if got := fail(&commandExitError{status: 7}, &stderr); got != exitCode(7) {
		t.Errorf("fail returned %d, want 7", got)
	}
	if stderr.Len() != 0 {
		t.Errorf("expected nothing on stderr for a failed command, got %q", stderr.String())
	}
}

func TestSystemPromptIncludesEnvironment(t *testing.T) {
	prompt := systemPrompt("")
	if prompt == "" {
		t.Fatal("systemPrompt returned empty string")
	}
	extra := systemPrompt("Always answer in haiku.")
	if extra == prompt {
		t.Error("extra system instructions were not appended")
	}
}
