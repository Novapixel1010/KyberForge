package runner

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"time"
)

// Defaults for shared-mode delivery checks (overridable on the Scheduler and
// with KF_DELIVERY_VISIBILITY_WAIT / KF_DELIVERY_FAILURE_PAUSE).
const (
	// DefaultVisibilityWait bounds how long the main server keeps re-checking
	// a file a shared-mode node reports, to ride out SMB/NFS directory-cache
	// lag right after the node wrote it.
	DefaultVisibilityWait = 3 * time.Second
	// DefaultPauseAfterDeliveryFailures is how many consecutive deliveries
	// with outputs the main server can't see pause a node's workers.
	DefaultPauseAfterDeliveryFailures = 2
)

// MacSMBNote is shown wherever shared mode over SMB is relevant.
const MacSMBNote = "Sharing the library over SMB with macOS is currently unstable (directory-cache lag, " +
	"file locks and .smbdelete files); use Network transfer mode for macOS nodes, or for any node while a Mac is connected to the share."

// ErrOutputNotVisible marks shared-mode deliveries whose output the main server
// could not see (missing or still incomplete) after the visibility wait.
var ErrOutputNotVisible = errors.New("output not visible on the main server")

type notVisibleError struct{ msg string }

func (e *notVisibleError) Error() string        { return e.msg }
func (e *notVisibleError) Is(target error) bool { return target == ErrOutputNotVisible }

func (s *Scheduler) visibilityWait() time.Duration {
	switch {
	case s.VisibilityWait < 0:
		return 0
	case s.VisibilityWait == 0:
		return DefaultVisibilityWait
	}
	return s.VisibilityWait
}

func (s *Scheduler) pauseAfter() int {
	switch {
	case s.PauseAfterDeliveryFailures < 0:
		return 0
	case s.PauseAfterDeliveryFailures == 0:
		return DefaultPauseAfterDeliveryFailures
	}
	return s.PauseAfterDeliveryFailures
}

// awaitVisible returns nil as soon as path exists (and, when the node
// reported a size, has that size). The first check is immediate, so normal
// deliveries pay nothing. Missing or short files are re-checked with backoff
// (250 ms, 500 ms, 1 s, 1 s, …) until wait is used up or ctx ends. It returns
// the last stat result and how long it waited (0 when the first check passed).
func awaitVisible(ctx context.Context, path string, size int64, wait time.Duration) (time.Duration, error) {
	start := time.Now()
	delay := 250 * time.Millisecond
	for attempt := 0; ; attempt++ {
		fi, err := os.Stat(path)
		switch {
		case err == nil && (size <= 0 || fi.Size() == size):
			if attempt == 0 {
				return 0, nil
			}
			return time.Since(start), nil
		case err == nil:
			err = fmt.Errorf("size %d of %d bytes", fi.Size(), size)
		case !errors.Is(err, fs.ErrNotExist):
			return time.Since(start), err // permission etc.: waiting won't help
		}
		left := wait - time.Since(start)
		if left <= 0 {
			return time.Since(start), err
		}
		select {
		case <-ctx.Done():
			return time.Since(start), errors.Join(err, ctx.Err())
		case <-time.After(min(delay, left)):
		}
		delay = min(delay*2, time.Second)
	}
}

// recordNotVisible counts a failed shared-mode delivery for the node and
// pauses it at the threshold. It returns text to append to the error.
func (s *Scheduler) recordNotVisible(ctx context.Context, nodeID string, jobID int64, cause string) string {
	limit := s.pauseAfter()
	name := nodeID
	if n, err := s.Store.GetNode(ctx, nodeID); err == nil {
		name = n.Name
	}
	reason := fmt.Sprintf("Paused automatically after %d consecutive shared-mode deliveries whose output the main server could not see "+
		"(last: %s). Check that the main server and this node see the same storage (try creating a file on one and listing it on the other), "+
		"then turn the node's workers back on. %s", limit, cause, MacSMBNote)
	count, paused, err := s.Store.RecordDeliveryFailure(ctx, nodeID, limit, reason)
	if err != nil {
		s.Log.Warn("could not record delivery failure", "node", name, "err", err)
		return ""
	}
	if paused {
		s.Log.Error("node paused after repeated shared-mode delivery failures", "node", name, "consecutive_failures", count, "last", cause)
		s.event(ctx, jobID, "error", nodeID, fmt.Sprintf("node %s paused: %d consecutive deliveries with outputs the main server could not see", name, count))
		s.changed()
		return fmt.Sprintf(" Node %q has been paused after %d consecutive failures like this; turn its workers back on in Settings → Workers once fixed.", name, count)
	}
	if limit > 0 {
		s.Log.Warn("shared-mode delivery not visible on the main server", "node", name, "consecutive_failures", count, "pause_after", limit)
		return fmt.Sprintf(" (consecutive failure %d of %d before this node is paused)", count, limit)
	}
	return ""
}
