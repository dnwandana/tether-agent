package acp

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/dnwandana/tether-agent/internal/fsutil"
)

// ErrSessionLocked is the error of AcquireSessionLock when another tether process holds the
// lock of the session and the agent.
//
//lint:ignore ST1005 the text is a fixed user message with full sentences.
var ErrSessionLocked = errors.New("acp: this coding agent session is in use by another tether process. Wait for it to finish, or use /new for a new session.")

// LockPath returns the lock file of the session and the agent. The name is a hash of the key,
// so a session id or an agent id cannot make a path.
func LockPath(dataDir, sessionID, agent string) string {
	sum := sha256.Sum256([]byte(sessionID + "\x00" + agent))
	name := hex.EncodeToString(sum[:])[:16]
	return filepath.Join(dataDir, "acp", "locks", name+".lock")
}

// AcquireSessionLock takes an exclusive, non-blocking flock on the lock file of the session and
// the agent. It creates the lock folder with mode 0700. The lock ends when the process exits,
// so a crashed process leaves no stale lock. release frees the lock and keeps the file.
func AcquireSessionLock(dataDir, sessionID, agent string) (release func() error, err error) {
	path := LockPath(dataDir, sessionID, agent)
	dir := filepath.Dir(path)
	h, err := fsutil.TryLock(path, fsutil.LockOptions{MkdirMode: 0o700})
	if err != nil {
		var pe *os.PathError
		switch {
		case errors.Is(err, fsutil.ErrLocked):
			return nil, ErrSessionLocked
		case errors.As(err, &pe) && pe.Op == "mkdir":
			return nil, fmt.Errorf("acp: cannot create the lock folder %s: %w", dir, err)
		case errors.As(err, &pe) && pe.Op == "open":
			return nil, fmt.Errorf("acp: cannot open the lock file %s: %w", path, err)
		}
		// Give only the cause of a flock error. The PathError adds "flock <path>:" to the text.
		if errors.As(err, &pe) && pe.Op == "flock" {
			err = pe.Err
		}
		return nil, fmt.Errorf("acp: cannot lock %s: %w", path, err)
	}
	return h.Release, nil
}
