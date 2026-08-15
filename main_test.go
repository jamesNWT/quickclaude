package main

import (
	"bytes"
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
