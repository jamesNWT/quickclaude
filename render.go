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

	// pause/resume, when set, bracket every visible write to w. They let a
	// spinner on a different writer (stderr, sharing the same terminal) hide
	// itself for the moment a line lands and reappear right under it, so the
	// gaps between visible chunks still show something is happening.
	pause  func()
	resume func()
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

// writeln writes s as a full line to w, pausing and resuming the spinner (if
// wired up) around the write so its character never lands mid-line.
func (b *blockRenderer) writeln(s string) {
	if b.pause != nil {
		b.pause()
	}
	fmt.Fprintln(b.w, s)
	b.wroteAny = true
	if b.resume != nil {
		b.resume()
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
	b.writeln(line)
}

func (b *blockRenderer) flushCodeBox() {
	content := strings.Join(b.codeLines, "\n")
	b.blocks = append(b.blocks, content)
	b.writeln(b.boxStyle.Render(content))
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

// reportError prints err in red behind a bold "qc:" prefix. It has no
// knowledge of any particular LLM provider — turning raw SDK errors into
// friendly text is each provider implementation's job (see claudeError) — and
// no opinion on what the failure means for the process, which is run's call
// alone (see fail). Color 9 is the terminal's own bright red, so the line
// matches whatever palette the user has chosen; lipgloss drops the styling
// entirely when stderr isn't a terminal.
func reportError(err error, stderr io.Writer) {
	red := lipgloss.NewRenderer(stderr).NewStyle().Foreground(lipgloss.Color("9"))
	fmt.Fprintf(stderr, "%s %s\n", red.Bold(true).Render("qc:"), red.Render(fmt.Sprint(err)))
}

// reportHint prints an indented, faint follow-up line under a reported
// error. A hint is advice on fixing the error above it, not a second thing
// that went wrong, so it deliberately doesn't repeat the "qc:" prefix — that
// would read as two separate failures.
func reportHint(msg string, stderr io.Writer) {
	faint := lipgloss.NewRenderer(stderr).NewStyle().Faint(true)
	fmt.Fprintf(stderr, "    %s\n", faint.Render(msg))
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
  qc how do I find files modified in the last 24 hours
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
// same terminal column via \r, until stopped. It's meant to cover every gap
// where nothing is visibly happening — the initial network round-trip, the
// time spent inside a fenced code block that blockRenderer buffers silently
// until the closing fence, and the pauses between streamed chunks once
// output has started. Callers pause it immediately before writing any real
// content and resume it right after, so it reappears under whatever was
// just printed rather than disappearing for good after the first chunk.
type spinner struct {
	w        io.Writer
	frames   []string
	interval time.Duration

	mu      sync.Mutex
	active  bool // currently drawn on screen (as opposed to paused)
	stopped bool // stop has completed; pause/resume become no-ops
	frame   int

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
	s.mu.Lock()
	s.active = true
	s.draw()
	s.mu.Unlock()

	go func() {
		defer close(s.doneCh)
		ticker := time.NewTicker(s.interval)
		defer ticker.Stop()
		for {
			select {
			case <-s.stopCh:
				s.mu.Lock()
				if s.active {
					s.clear()
					s.active = false
				}
				s.stopped = true
				s.mu.Unlock()
				return
			case <-ticker.C:
				s.mu.Lock()
				if s.active {
					s.frame++
					s.draw()
				}
				s.mu.Unlock()
			}
		}
	}()
}

// draw and clear must be called with mu held.
func (s *spinner) draw() {
	style := lipgloss.NewRenderer(s.w).NewStyle().Faint(true)
	fmt.Fprintf(s.w, "\r%s", style.Render(s.frames[s.frame%len(s.frames)]))
}

func (s *spinner) clear() {
	fmt.Fprint(s.w, "\r \r")
}

// pause hides the spinner so other output can be written cleanly to the
// same terminal, without stopping its ticking goroutine — resume brings it
// back on what is now the current line. Safe to call after stop (a no-op).
func (s *spinner) pause() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped || !s.active {
		return
	}
	s.clear()
	s.active = false
}

// resume redraws the spinner immediately on the current line. Call after
// writing output so the spinner reappears under whatever was just printed,
// signaling that streaming is still in progress. Safe to call after stop
// (a no-op) so a caller can't accidentally leave a stray spinner character
// behind once the request has finished.
func (s *spinner) resume() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped || s.active {
		return
	}
	s.active = true
	s.draw()
}

// stop is safe to call more than once (e.g. unconditionally after the
// request finishes, even if pause/resume were already toggling it).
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
