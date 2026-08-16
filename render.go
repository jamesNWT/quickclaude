package main

import (
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/lipgloss"
)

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
		// Top/bottom rule only, no side borders — a full box puts border
		// characters right next to the command text, which get swept up in
		// a drag-select or triple-click when copying it.
		boxStyle: lipgloss.NewRenderer(w).NewStyle().
			Border(lipgloss.RoundedBorder(), true, false).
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
// ends, then — if anything was written at all — prints a trailing newline so
// the terminal cursor lands cleanly before the next shell prompt.
func (b *blockRenderer) Close() {
	b.flushPending()
	if b.wroteAny {
		fmt.Fprintln(b.w)
	}
}

// flushPending handles the leftover fragment in pending. The model's final
// chunk is often the closing ``` with no newline after it, so that leftover
// fragment is still checked for a fence marker — otherwise a well-formed
// block would wrongly fall through to the unterminated-fence case below. A
// code fence that truly never closes is printed as plain text rather than
// boxed, since we can't know the block is finished.
func (b *blockRenderer) flushPending() {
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

// reportError prints a styled "qc:" prefix followed by err's message. It has
// no knowledge of any particular LLM provider — turning raw SDK errors into
// friendly text is each provider implementation's job (see claudeError).
func reportError(err error, stderr io.Writer) int {
	prefix := lipgloss.NewRenderer(stderr).NewStyle().Bold(true).Foreground(lipgloss.Color("9")).Render("qc:")
	fmt.Fprintf(stderr, "%s %v\n", prefix, err)
	return 1
}

func printVersion(w io.Writer, v string) {
	bold := lipgloss.NewRenderer(w).NewStyle().Bold(true)
	fmt.Fprintf(w, "%s %s\n", bold.Render("quickclaude"), v)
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

// spinner prints a rotating |/-\ to w on a fixed interval, overwriting the
// same terminal column via \r, until stopped. It's meant to cover the gap
// before a model produces its first visible output — including the initial
// network round-trip and, notably, the time spent inside a fenced code
// block, which blockRenderer buffers silently until the closing fence.
// Callers are expected to stop it the moment any real content is written.
type spinner struct {
	w        io.Writer
	frames   []string
	interval time.Duration
	stopCh   chan struct{}
	doneCh   chan struct{}
	stopOnce sync.Once
}

func newSpinner(w io.Writer) *spinner {
	return &spinner{
		w:        w,
		frames:   []string{"|", "/", "-", "\\"},
		interval: 100 * time.Millisecond,
		stopCh:   make(chan struct{}),
		doneCh:   make(chan struct{}),
	}
}

func (s *spinner) start() {
	style := lipgloss.NewRenderer(s.w).NewStyle().Faint(true)
	go func() {
		defer close(s.doneCh)
		draw := func(i int) { fmt.Fprintf(s.w, "\r%s", style.Render(s.frames[i%len(s.frames)])) }
		draw(0)
		ticker := time.NewTicker(s.interval)
		defer ticker.Stop()
		for i := 1; ; i++ {
			select {
			case <-s.stopCh:
				fmt.Fprint(s.w, "\r \r")
				return
			case <-ticker.C:
				draw(i)
			}
		}
	}()
}

// stop is safe to call more than once (e.g. once from the onText callback
// when content first arrives, and unconditionally again after the request
// finishes to cover the zero-output case).
func (s *spinner) stop() {
	s.stopOnce.Do(func() {
		close(s.stopCh)
		<-s.doneCh
	})
}

// stderrIsTerminal reports whether w is an interactive terminal, in which
// case it's safe to draw a \r-overwritten spinner on it. Non-*os.File
// writers (tests, or stderr redirected to a file/pipe) never qualify.
func stderrIsTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeCharDevice != 0
}
