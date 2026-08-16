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

func TestBlockRendererBoxesFencedCode(t *testing.T) {
	var buf bytes.Buffer
	r := newBlockRenderer(&buf)

	// Split across chunks the way SSE deltas would, including a fence
	// marker split across two chunks.
	chunks := []string{
		"Here's how to do it:\n\n``", "`bash\n",
		"find . -mtime", " -1\n",
		"```\n\nThat finds files modified in the last day.\n",
	}
	for _, c := range chunks {
		r.Feed(c)
	}
	r.Close()

	out := buf.String()
	if !strings.Contains(out, "Here's how to do it:") {
		t.Errorf("missing leading text, got: %q", out)
	}
	if !strings.Contains(out, "find . -mtime -1") {
		t.Errorf("missing code content, got: %q", out)
	}
	if !strings.Contains(out, "That finds files modified in the last day.") {
		t.Errorf("missing trailing text, got: %q", out)
	}
	if strings.Contains(out, "```") {
		t.Errorf("fence markers should not appear in rendered output, got: %q", out)
	}
	if !r.wroteAny {
		t.Error("wroteAny should be true after rendering content")
	}
}

func TestBlockRendererClosingFenceAsFinalChunkNoNewline(t *testing.T) {
	var buf bytes.Buffer
	r := newBlockRenderer(&buf)

	// The model's final chunk is often the closing fence with no trailing
	// newline — regression test for a bug where this fell through to the
	// unterminated-fence fallback instead of closing the block.
	chunks := []string{"```bash\n", "echo \"Hello World\"\n", "```"}
	for _, c := range chunks {
		r.Feed(c)
	}
	r.Close()

	if len(r.blocks) != 1 {
		t.Fatalf("expected 1 captured block, got %d: %q", len(r.blocks), r.blocks)
	}
	if r.blocks[0] != `echo "Hello World"` {
		t.Errorf("unexpected block content: %q", r.blocks[0])
	}
	if strings.Contains(buf.String(), "```") {
		t.Errorf("fence marker leaked into output: %q", buf.String())
	}
}

func TestBlockRendererUnterminatedFenceFallsBackToPlainText(t *testing.T) {
	var buf bytes.Buffer
	r := newBlockRenderer(&buf)
	r.Feed("```bash\necho hi")
	r.Close()

	out := buf.String()
	if !strings.Contains(out, "echo hi") {
		t.Errorf("expected unterminated fence content to still be printed, got: %q", out)
	}
}

func TestBlockRendererPlainTextUnaffected(t *testing.T) {
	var buf bytes.Buffer
	r := newBlockRenderer(&buf)
	r.Feed("just plain text\n")
	r.Close()

	if got := buf.String(); got != "just plain text\n" {
		t.Errorf("plain text should pass through unchanged, got: %q", got)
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

func TestBuildParamsReflectsFlags(t *testing.T) {
	cfg := cliConfig{
		model:     "claude-opus-5",
		effort:    "high",
		maxTokens: 2048,
		system:    "Always answer in haiku.",
	}
	params := buildParams(cfg, "how do I list files")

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
	if len(params.System) != 1 || !strings.Contains(params.System[0].Text, "Always answer in haiku.") {
		t.Errorf("system prompt missing -system extra text: %+v", params.System)
	}
}

func TestBuildParamsOmitsEffortWhenEmpty(t *testing.T) {
	cfg := cliConfig{model: "claude-sonnet-5", maxTokens: 1024}
	params := buildParams(cfg, "question")
	if params.OutputConfig.Effort != "" {
		t.Errorf("expected empty effort to leave OutputConfig unset, got %q", params.OutputConfig.Effort)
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
