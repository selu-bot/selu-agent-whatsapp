package session

import (
	"os"
	"sync"
	"time"
)

// The pairing log is also kept in a file beside the store, in the person's
// private volume: the server takes a container away a few minutes after an
// attempt that did not link, and its log goes with it, while the volume
// stays until the person disconnects the skill.  The file holds the lines
// of the pairing log and nothing else, so no number, code, name or text
// (see note), each with the time it was written.

// TrailName is the file's name in the store's directory.
const TrailName = "pairing.log"

// The file starts again once it is this large.
const trailLimit = 256 << 10

type trail struct {
	mu   sync.Mutex
	file *os.File
}

// KeepTrail makes the pairing log be written to path as well.  A file that
// can't be opened is done without: linking does not depend on it.
func (s *Session) KeepTrail(path string) {
	flags := os.O_CREATE | os.O_WRONLY | os.O_APPEND
	if info, err := os.Stat(path); err == nil && info.Size() > trailLimit {
		flags |= os.O_TRUNC
	}
	file, err := os.OpenFile(path, flags, 0o600)
	if err != nil {
		return
	}
	s.trail.mu.Lock()
	if s.trail.file != nil {
		s.trail.file.Close()
	}
	s.trail.file = file
	s.trail.mu.Unlock()
}

func (t *trail) write(at time.Time, line string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.file != nil {
		_, _ = t.file.WriteString(at.UTC().Format(time.RFC3339) + " " + line + "\n")
	}
}

func (t *trail) close() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.file != nil {
		t.file.Close()
		t.file = nil
	}
}
