package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestSpinnerStopIsIdempotentAndClearsLine(t *testing.T) {
	var buf bytes.Buffer
	sp := newSpinner(&buf)
	sp.start()
	sp.stop()
	sp.stop() // must not panic (e.g. double-close a channel)

	if got := buf.String(); !strings.HasSuffix(got, "\r \r") {
		t.Errorf("expected output to end with a line-clearing \\r \\r, got %q", got)
	}
}

func TestStderrIsTerminalFalseForNonFileWriter(t *testing.T) {
	var buf bytes.Buffer
	if stderrIsTerminal(&buf) {
		t.Error("expected a bytes.Buffer to never be treated as a terminal")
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

	// The content's own newline (from Feed) plus Close's trailing newline
	// (since something was written) both appear.
	if got := buf.String(); got != "just plain text\n\n" {
		t.Errorf("plain text should pass through unchanged plus a trailing blank line, got: %q", got)
	}
}

func TestBlockRendererClosePrintsTrailingNewlineWhenWroteAny(t *testing.T) {
	var buf bytes.Buffer
	r := newBlockRenderer(&buf)
	r.Feed("hello")
	r.Close()

	if got := buf.String(); got != "hello\n" {
		t.Errorf("expected a trailing newline after Close, got %q", got)
	}
}

func TestBlockRendererCloseNoTrailingNewlineWhenNothingWritten(t *testing.T) {
	var buf bytes.Buffer
	r := newBlockRenderer(&buf)
	r.Close()

	if got := buf.String(); got != "" {
		t.Errorf("expected no output when nothing was fed, got %q", got)
	}
}
