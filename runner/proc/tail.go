// Package proc contains helpers for running external tools (ffmpeg, ffprobe,
// lz4) with captured diagnostics, so failures always carry a reason.
package proc

import (
	"bytes"
	"strings"
	"sync"
)

// Tail is an io.Writer that keeps the last N bytes written to it.
type Tail struct {
	mu  sync.Mutex
	max int
	buf []byte
}

// NewTail creates a tail buffer of max bytes.
func NewTail(max int) *Tail { return &Tail{max: max} }

// Write implements io.Writer.
func (t *Tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if over := len(t.buf) - t.max; over > 0 {
		t.buf = append([]byte(nil), t.buf[over:]...)
	}
	return len(p), nil
}

// String returns the captured text.
func (t *Tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(bytes.ToValidUTF8(t.buf, []byte("?")))
}

// LastLine returns the last non-empty line, useful as a one-line failure reason.
func (t *Tail) LastLine() string {
	lines := strings.Split(strings.TrimSpace(strings.ReplaceAll(t.String(), "\r", "\n")), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if l := strings.TrimSpace(lines[i]); l != "" {
			return l
		}
	}
	return ""
}

// ErrorLines returns up to n lines that look like errors, else the last n lines.
func (t *Tail) ErrorLines(n int) string {
	lines := strings.Split(strings.ReplaceAll(t.String(), "\r", "\n"), "\n")
	var hits []string
	for _, l := range lines {
		ll := strings.ToLower(l)
		if strings.Contains(ll, "error") || strings.Contains(ll, "invalid") || strings.Contains(ll, "failed") ||
			strings.Contains(ll, "no such") || strings.Contains(ll, "cannot") || strings.Contains(ll, "unknown") ||
			strings.Contains(ll, "not supported") || strings.Contains(ll, "permission denied") {
			hits = append(hits, strings.TrimSpace(l))
		}
	}
	if len(hits) == 0 {
		return t.LastLine()
	}
	if len(hits) > n {
		hits = hits[len(hits)-n:]
	}
	return strings.Join(hits, " | ")
}
