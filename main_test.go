package main

import "testing"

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
