// Package contract defines the thin harness boundaries.
package contract

import (
	"context"
	"errors"
	"slices"
	"time"
)

var ErrModelProtocol = errors.New("malformed model response")
var ErrAppendNotStarted = errors.New("event append not started")

type RunStatus string
type EventKind string
type SentinelMode string

const (
	StatusRunning         RunStatus = "running"
	StatusComplete        RunStatus = "complete"
	StatusIncomplete      RunStatus = "incomplete"
	StatusBudgetExhausted RunStatus = "budget_exhausted"

	EventStarted          EventKind = "started"
	EventInventory        EventKind = "inventory"
	EventCommand          EventKind = "command"
	EventCommandApproval  EventKind = "command_approval"
	EventResult           EventKind = "result"
	EventJobResult        EventKind = "job_result"
	EventJobReleased      EventKind = "job_released"
	EventJobReleaseFailed EventKind = "job_release_failed"
	EventReport           EventKind = "report"
	EventProtocolRejected EventKind = "protocol_rejected"

	WorkerWorkspace                            = "/workspace"
	WorkerShell                                = "/bin/bash"
	NetworkNone                                = "none"
	NetworkHost, NetworkBridge, NetworkDefault = "host", "bridge", "default"
	DefaultOutputBytes                         = 256 << 10
	ToolUnavailable                            = "unavailable"

	StorageDriverSQLite              = "sqlite"
	SentinelAuto        SentinelMode = "auto"
	SentinelPrompt      SentinelMode = "prompt"
	WorkerUserRoot                   = "root"
	WorkerUserIncident               = "incident"
)

func (k EventKind) Valid() bool {
	return slices.Contains([]EventKind{EventStarted, EventInventory, EventCommand, EventCommandApproval, EventResult,
		EventJobResult, EventJobReleased, EventJobReleaseFailed, EventReport, EventProtocolRejected}, k)
}
func (s RunStatus) Terminal() bool {
	return s == StatusComplete || s == StatusIncomplete || s == StatusBudgetExhausted
}

type Repository struct {
	Name        string `yaml:"name" json:"name"`
	URL         string `yaml:"url" json:"url"`
	Description string `yaml:"description" json:"description"`
	Revision    string `yaml:"revision,omitempty" json:"revision,omitempty"`
}

func (m SentinelMode) Validate() error {
	if m != "" && m != SentinelAuto && m != SentinelPrompt {
		return errors.New("sentinel must be auto or prompt")
	}
	return nil
}

type WorkerSpec struct {
	RunID, Image, User, Workspace, Shell, Network string
	Tools, Packages                               []string
	Repositories                                  []Repository
	WorkspaceScratchMiB, TmpScratchMiB            int64
	Env                                           map[string]string
	PublicEnvKeys                                 []string // unclassified values must be redacted
	MaxOutputBytes                                int
}
type Inventory struct {
	Environment            string            `json:"environment,omitempty"`
	Tools                  map[string]string `json:"tools"`
	Revisions              map[string]string `json:"revisions"`
	RepositoryDescriptions map[string]string `json:"repository_descriptions,omitempty"`
	Access                 []string          `json:"access"`
}
type Command struct {
	Shell string `json:"shell"`
	CWD   string `json:"cwd"`
}
type Result struct {
	Stdout           string        `json:"stdout"`
	Stderr           string        `json:"stderr"`
	ExitCode         int           `json:"exit_code"`
	Duration         time.Duration `json:"duration_ns"`
	Truncated        bool          `json:"truncated"`
	Running          bool          `json:"running,omitempty"`
	JobDirectory     string        `json:"job_directory,omitempty"`
	PID              int           `json:"pid,omitempty"`
	ProcessGroup     bool          `json:"process_group,omitempty"`
	EvidenceID       string        `json:"evidence_id"`
	EvidenceAlias    string        `json:"evidence_alias,omitempty"`
	CompletedCapture string        `json:"-"` // Release only after recording the result.
}
type Worker interface {
	Inventory(context.Context) (Inventory, error)
	Exec(context.Context, Command) (Result, error)
	Close() error
}

// Release only after recording the result. Ready with err marks a failed
// capture, which must be cleaned up with the worker.
type JobCollector interface {
	ObserveJob(context.Context, string) (result Result, ready bool, err error)
	ReleaseJob(context.Context, string) error
}

type Environment interface {
	Provision(context.Context, WorkerSpec) (Worker, error)
}

type CommandCall struct {
	ID      string
	Command Command
}
type Decision struct {
	Calls      []CommandCall `json:"-"`
	Content    string        `json:"-"` // assistant text accompanying a tool-call batch
	Report     string        `json:"report,omitempty"`
	Tokens     int           `json:"-"`
	Diagnostic string        `json:"-"` // rejected visible tool arguments, redacted by the engine
}
type Input struct {
	Instructions, Task string
	Inventory          Inventory
	History            []Exchange
	JobUpdates         []JobUpdate
	Feedback           string
}

type JobUpdate struct {
	AfterExchange int
	Event         Event
}

type Exchange struct {
	Command          Command `json:"command"`
	Result           Result  `json:"result"`
	Batch            int     `json:"batch,omitempty"` // zero denotes a legacy, individual exchange
	ToolCallID       string  `json:"tool_call_id,omitempty"`
	AssistantContent string  `json:"assistant_content,omitempty"`
}
type Model interface {
	Decide(context.Context, Input) (Decision, error)
}

type RunMetadata struct {
	ModelID                    string               `json:"model_id,omitempty"`
	OperatorInstructionsSHA256 string               `json:"operator_instructions_sha256,omitempty"`
	Timeout                    time.Duration        `json:"timeout_ns,omitempty"`
	MaxIterations              int                  `json:"max_iterations,omitempty"`
	MaxTokens                  int                  `json:"max_tokens,omitempty"`
	MaxOutputBytes             int                  `json:"max_output_bytes,omitempty"`
	WorkspaceScratchMiB        int64                `json:"workspace_scratch_mib,omitempty"`
	TmpScratchMiB              int64                `json:"tmp_scratch_mib,omitempty"`
	ConfiguredImage            string               `json:"configured_image,omitempty"`
	Repositories               []ConfiguredRevision `json:"repositories,omitempty"`
}

type ConfiguredRevision struct {
	Name     string `json:"name"`
	Revision string `json:"revision,omitempty"`
}

type Event struct {
	RunID      string       `json:"run_id"`
	Sequence   int          `json:"sequence"`
	At         time.Time    `json:"at"`
	Kind       EventKind    `json:"kind"`
	Task       string       `json:"task,omitempty"`
	Metadata   *RunMetadata `json:"run_metadata,omitempty"`
	Inventory  *Inventory   `json:"inventory,omitempty"`
	Command    *Command     `json:"command,omitempty"`
	Result     *Result      `json:"result,omitempty"`
	Message    string       `json:"message,omitempty"`
	Tokens     int          `json:"tokens,omitempty"`
	Batch      int          `json:"batch,omitempty"`
	ToolCallID string       `json:"tool_call_id,omitempty"`
}
type RunResult struct {
	RunID       string    `json:"run_id"`
	Status      RunStatus `json:"status"`
	Report      string    `json:"report"`
	EvidenceIDs []string  `json:"evidence_ids"`
	Iterations  int       `json:"iterations"`
	Tokens      int       `json:"tokens"`
	StartedAt   time.Time `json:"started_at"`
	FinishedAt  time.Time `json:"finished_at"`
	Finalized   bool      `json:"-"`
}
type Store interface {
	Append(context.Context, Event) error
	Finish(context.Context, RunResult) error
}
