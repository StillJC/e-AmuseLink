package app

import (
	"strings"
	"sync"
)

// The most recent log lines kept in memory for the management interface: at most ringLines lines of at most
// ringLineBytes bytes each. The log itself is unchanged; this is another copy of what it writes, never read from the
// log files.
const (
	ringLines     = 500
	ringLineBytes = 2048
)

type logRing struct {
	mu      sync.Mutex
	lines   [ringLines]string
	next    int // where the next line goes
	count   int
	partial strings.Builder // a line written in parts, until its newline
}

func (r *logRing) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	text := string(p)
	for {
		i := strings.IndexByte(text, '\n')
		if i < 0 {
			if r.partial.Len()+len(text) <= ringLineBytes {
				r.partial.WriteString(text)
			}
			return len(p), nil
		}
		line := text[:i]
		if r.partial.Len() > 0 {
			line = r.partial.String() + line
			r.partial.Reset()
		}
		r.add(strings.TrimRight(line, "\r"))
		text = text[i+1:]
	}
}

func (r *logRing) add(line string) {
	if len(line) > ringLineBytes {
		line = line[:ringLineBytes] + "...[cut]"
	}
	r.lines[r.next] = line
	r.next = (r.next + 1) % ringLines
	r.count = min(r.count+1, ringLines)
}

// snapshot returns the kept lines, oldest first.
func (r *logRing) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, 0, r.count)
	for i := r.count; i > 0; i-- {
		out = append(out, r.lines[(r.next-i+ringLines)%ringLines])
	}
	return out
}
