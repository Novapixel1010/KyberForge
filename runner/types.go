// Package runner contains the job queue scheduler (leases, heartbeats and
// recovery), the FFprobe library scanner and the worker agent that executes
// plugins on local or remote nodes.
package runner

import (
	"errors"

	"github.com/novapixel1010/kyberforge/runner/plugins"
	"github.com/novapixel1010/kyberforge/runner/probe"
	"github.com/novapixel1010/kyberforge/store"
)

// LeaseSeconds is how long a claimed job stays leased without a heartbeat.
const LeaseSeconds = 60

// LocalNodeID is the id of the coordinator's built-in node.
const LocalNodeID = "local"

// ErrUnauthorized means the coordinator no longer recognises this node.
var ErrUnauthorized = errors.New("node is not paired with this server (unlinked or key rotated)")

// Heartbeat is sent periodically by every node.
type Heartbeat struct {
	Hardware      *store.Hardware `json:"hardware,omitempty"`
	ActiveWorkers int             `json:"active_workers"`
	Version       string          `json:"version"`
	// Started is true on the first heartbeat after the node process starts; the
	// scheduler then immediately releases jobs the node held before restarting.
	Started bool `json:"started"`
}

// NodeConfig is the desired state returned to a node on each heartbeat.
type NodeConfig struct {
	NodeID         string `json:"node_id"`
	NodeName       string `json:"node_name"`
	WorkersEnabled bool   `json:"workers_enabled"`
	WorkerCount    int    `json:"worker_count"`
	// Plugins is the set of repository packages the node must have installed.
	Plugins []plugins.Sync `json:"plugins"`
	// TransferMode is "network" (download/upload) or "shared" (direct mounts).
	TransferMode string `json:"transfer_mode"`
	// SourceDir/DestDir are the library's container paths, which a shared-mode
	// node must see at exactly the same paths.
	SourceDir string `json:"source_dir"`
	DestDir   string `json:"dest_dir"`
	// SourceMarker/DestMarker are the library identity written by the main
	// server into each directory (empty if it could not write one). A node
	// proves it sees the same storage by reading the same value.
	SourceMarker string `json:"source_marker,omitempty"`
	DestMarker   string `json:"dest_marker,omitempty"`
}

// MarkerFile is the hidden file that identifies the shared library storage.
const MarkerFile = ".kyberforge-library-id"

// Assignment is a leased job sent to a worker.
type Assignment struct {
	JobID      int64          `json:"job_id"`
	SourcePath string         `json:"source_path"`
	RelPath    string         `json:"rel_path"`
	PluginID   string         `json:"plugin_id"`
	Config     map[string]any `json:"config"`
	Probe      *probe.Info    `json:"probe,omitempty"`
	Size       int64          `json:"size"`
	// TransferMode decides how the node gets the input and returns the output.
	TransferMode string `json:"transfer_mode"`
	// DestDir is where the output goes (used directly in shared mode).
	DestDir     string `json:"dest_dir"`
	Attempt     int    `json:"attempt"`
	MaxAttempts int    `json:"max_attempts"`
}

// LogLine is a log message forwarded from a worker to the job's event log.
type LogLine struct {
	Level   string `json:"level"`
	Message string `json:"message"`
}

// ProgressReport is sent by a worker while it holds a lease.
type ProgressReport struct {
	Stage    string    `json:"stage"`
	Progress float64   `json:"progress"`
	Logs     []LogLine `json:"logs,omitempty"`
}

// FailReport is sent by a worker when a job fails or is cancelled.
type FailReport struct {
	Reason    string `json:"reason"`
	LogTail   string `json:"log_tail"`
	Cancelled bool   `json:"cancelled"`
}
