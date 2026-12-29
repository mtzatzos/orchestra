// Package domain contains the types and the state machine. It does no I/O.
package domain

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// ItemState is the state of a work item.
type ItemState string

const (
	// ItemBlocked: a step that the item needs is not complete.
	ItemBlocked    ItemState = "blocked"
	ItemQueued     ItemState = "queued"
	ItemRunning    ItemState = "running"
	ItemNeedsInput ItemState = "needs_input"
	// ItemAwaitingApproval: a round is finished and the user must decide.
	ItemAwaitingApproval ItemState = "awaiting_approval"
	// ItemInReview: a round is finished and the conductor must decide.
	ItemInReview  ItemState = "in_review"
	ItemDone      ItemState = "done"
	ItemFailed    ItemState = "failed"
	ItemCancelled ItemState = "cancelled"
)

// ItemStates lists all the work item states in board order.
var ItemStates = []ItemState{ItemBlocked, ItemQueued, ItemRunning, ItemNeedsInput, ItemAwaitingApproval, ItemInReview, ItemDone, ItemFailed, ItemCancelled}

// RunState is the state of one attempt at a work item.
type RunState string

const (
	RunStarting   RunState = "starting"
	RunRunning    RunState = "running"
	RunNeedsInput RunState = "needs_input"
	// At a gate the agent is alive and idle, and does not occupy a slot.
	RunAwaitingApproval RunState = "awaiting_approval"
	RunInReview         RunState = "in_review"
	RunSucceeded        RunState = "succeeded"
	RunFailed           RunState = "failed"
	RunCancelled        RunState = "cancelled"
	RunLost             RunState = "lost"
)

// Active reports whether the run still occupies a slot.
func (s RunState) Active() bool {
	return s == RunStarting || s == RunRunning || s == RunNeedsInput
}

// AtGate reports whether a finished round waits for a decision.
func (s RunState) AtGate() bool { return s == RunAwaitingApproval || s == RunInReview }

// Ended reports whether the run is over.
func (s RunState) Ended() bool { return !s.Active() && !s.AtGate() }

// ItemState gives the work item state that agrees with a run state.
func (s RunState) ItemState() ItemState {
	switch s {
	case RunStarting, RunRunning:
		return ItemRunning
	case RunNeedsInput:
		return ItemNeedsInput
	case RunAwaitingApproval:
		return ItemAwaitingApproval
	case RunInReview:
		return ItemInReview
	case RunSucceeded:
		return ItemDone
	case RunCancelled:
		return ItemCancelled
	default:
		return ItemFailed
	}
}

var runMoves = map[RunState][]RunState{
	RunStarting:         {RunRunning, RunSucceeded, RunFailed, RunCancelled, RunLost},
	RunRunning:          {RunNeedsInput, RunAwaitingApproval, RunInReview, RunSucceeded, RunFailed, RunCancelled, RunLost},
	RunNeedsInput:       {RunRunning, RunAwaitingApproval, RunInReview, RunSucceeded, RunFailed, RunCancelled, RunLost},
	RunAwaitingApproval: {RunRunning, RunSucceeded, RunCancelled},
	RunInReview:         {RunRunning, RunAwaitingApproval, RunSucceeded, RunCancelled},
}

var itemMoves = map[ItemState][]ItemState{
	ItemBlocked:          {ItemQueued, ItemCancelled},
	ItemQueued:           {ItemRunning, ItemCancelled},
	ItemRunning:          {ItemNeedsInput, ItemAwaitingApproval, ItemInReview, ItemDone, ItemFailed, ItemCancelled},
	ItemNeedsInput:       {ItemRunning, ItemAwaitingApproval, ItemInReview, ItemDone, ItemFailed, ItemCancelled},
	ItemAwaitingApproval: {ItemRunning, ItemDone, ItemCancelled},
	ItemInReview:         {ItemRunning, ItemAwaitingApproval, ItemDone, ItemCancelled},
	ItemFailed:           {ItemQueued, ItemBlocked},
	ItemCancelled:        {ItemQueued, ItemBlocked},
}

// CheckRunMove returns a conflict error if a run cannot go from one state to the other.
func CheckRunMove(from, to RunState) error { return checkMove("run", runMoves, from, to) }

// CheckItemMove returns a conflict error if an item cannot go from one state to the other.
func CheckItemMove(from, to ItemState) error { return checkMove("work item", itemMoves, from, to) }

func checkMove[S ~string](what string, moves map[S][]S, from, to S) error {
	for _, s := range moves[from] {
		if s == to {
			return nil
		}
	}
	return Errorf(Conflict, "a %s cannot go from %s to %s", what, from, to)
}

// InputKind tells what an agent waits for.
type InputKind string

const (
	// InputMessage: the turn ended without a result. The agent waits at its prompt.
	InputMessage InputKind = "message"
	// InputQuestion: the agent shows a question dialog.
	InputQuestion InputKind = "question"
	// InputPermission: the agent shows a permission dialog.
	InputPermission InputKind = "permission"
)

// Project is a registered git repository.
type Project struct {
	ID         int64     `json:"id"`
	Name       string    `json:"name"`
	RepoPath   string    `json:"repo_path"`
	BaseBranch string    `json:"base_branch"`
	CreatedAt  time.Time `json:"created_at"`
}

// Item is one instance of a step, for one agent.
type Item struct {
	ID        int64    `json:"id"`
	TaskID    int64    `json:"task_id"`
	TaskTitle string   `json:"task_title"`
	StepID    string   `json:"step_id"`
	Kind      ItemKind `json:"kind"`
	Position  int      `json:"position"` // order of the step in the task
	Model     string   `json:"model"`    // empty: the default of the worker
	// Target is what a conductor item decides about. It is nil for other items.
	Target         *Target   `json:"target,omitempty"`
	Gate           Gate      `json:"gate"`
	Criteria       string    `json:"criteria"`
	ProjectID      int64     `json:"project_id"`
	Project        string    `json:"project"`
	Title          string    `json:"title"`
	Prompt         string    `json:"prompt"`
	State          ItemState `json:"state"`
	Priority       int       `json:"priority"`
	PermissionMode string    `json:"permission_mode"`
	Source         string    `json:"source"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
	// Run is the latest run. It is nil before the first claim.
	Run *Run `json:"run"`
}

// BlockRef identifies the place where the runtime executes an agent.
type BlockRef struct {
	SessionID string `json:"session_id"`
	WindowID  string `json:"window_id"`
	BlockID   string `json:"block_id"`
}

// Run is one attempt at a work item.
type Run struct {
	ID       int64     `json:"id"`
	ItemID   int64     `json:"work_item_id"`
	Attempt  int       `json:"attempt"`
	Round    int       `json:"round"`
	Model    string    `json:"model"`
	State    RunState  `json:"state"`
	Block    *BlockRef `json:"block"`
	Label    string    `json:"label"`
	Worktree string    `json:"worktree_path"`
	Branch   string    `json:"branch"`
	// BaseCommit and BaseTree are the state of the worktree when the step
	// started. The tree also contains the files that were not committed.
	BaseCommit string `json:"base_commit"`
	BaseTree   string `json:"-"`
	HeadCommit string `json:"head_commit"`
	// InputKind is set only in the needs_input state. InputDetail is also set
	// at a gate, when the conductor has a question for the user.
	InputKind   InputKind `json:"needs_input_kind,omitempty"`
	InputDetail string    `json:"needs_input_detail,omitempty"`
	Result      *Result   `json:"result"`
	// Commits is the number of commits on the branch when the run finished.
	Commits        *int       `json:"commits"`
	Error          string     `json:"error,omitempty"`
	StartedAt      time.Time  `json:"started_at"`
	TurnStartedAt  *time.Time `json:"turn_started_at"`
	LastActivityAt time.Time  `json:"last_activity_at"`
	FinishedAt     *time.Time `json:"finished_at"`
}

// Event is an append-only record in the timeline of a work item.
type Event struct {
	ID        int64          `json:"id"`
	ItemID    int64          `json:"work_item_id"`
	RunID     *int64         `json:"run_id"`
	Type      string         `json:"type"`
	Payload   map[string]any `json:"payload"`
	CreatedAt time.Time      `json:"created_at"`
}

// Result is what the agent reports when it finishes.
type Result struct {
	Status  string `json:"status"`
	Summary string `json:"summary"`
	// Questions are for the reviewer of the round. They do not stop the agent.
	Questions []OpenQuestion `json:"questions,omitempty"`
}

// OpenQuestion is a question of an agent to the reviewer of its round.
type OpenQuestion struct {
	Question string `json:"question"`
	// Options are suggested answers, the recommended one first. A different
	// answer is always permitted.
	Options []string `json:"options"`
}

// SignalKind is a normalized notification about a run.
type SignalKind string

const (
	SignalTurnStarted SignalKind = "turn_started"
	SignalTurnEnded   SignalKind = "turn_ended"
	SignalNeedsInput  SignalKind = "needs_input"
	SignalExited      SignalKind = "exited"
	// SignalIdle: the agent waits at its prompt. After a turn, this is the end
	// of the turn. Before the first turn, the agent only starts up.
	SignalIdle SignalKind = "idle"
)

// Signal is one notification from the runtime about a block.
type Signal struct {
	BlockID string
	Kind    SignalKind
	Input   InputKind // only for SignalNeedsInput
	Detail  string
	At      time.Time
}

// Status describes the control loop.
type Status struct {
	LastTick       *time.Time `json:"last_tick"`
	TickSeconds    float64    `json:"tick_seconds"`
	ActiveRuns     int        `json:"active_runs"`
	Capacity       int        `json:"capacity"`
	RexReachable   bool       `json:"rex_reachable"`
	RexError       string     `json:"rex_error,omitempty"`
	Modes          []string   `json:"permission_modes"`
	PermissionMode string     `json:"default_permission_mode"`
}

// Reply is the answer of a human to a blocked agent. Exactly one field is set.
type Reply struct {
	// Text goes to the agent as a message. An open dialog is dismissed first,
	// thus a text reply never approves a permission request.
	Text string `json:"text,omitempty"`
	// Keys are pressed in the terminal as they are, for example "1" or "enter".
	Keys []string `json:"keys,omitempty"`
}

var namedKeys = map[string]bool{"enter": true, "escape": true, "up": true, "down": true, "left": true, "right": true, "tab": true, "space": true}

// Validate checks that the reply is text or permitted keys.
func (r Reply) Validate() error {
	if (strings.TrimSpace(r.Text) == "") == (len(r.Keys) == 0) {
		return Errorf(Invalid, "a reply must have text or keys, and not the two together")
	}
	for _, k := range r.Keys {
		if !namedKeys[k] && !(len(k) == 1 && k[0] >= '0' && k[0] <= '9') {
			return Errorf(Invalid, "key %q is not permitted; use 0-9, enter, escape, up, down, left, right, tab or space", k)
		}
	}
	return nil
}

// Code classifies an error that a user can correct.
type Code string

const (
	NotFound Code = "not_found"
	Conflict Code = "conflict"
	Invalid  Code = "invalid"
	// Uncommitted is a conflict: the action would discard changes that are not committed.
	Uncommitted Code = "uncommitted"
)

// Error is an error that a user can correct.
type Error struct {
	Code    Code
	Message string
}

func (e *Error) Error() string { return e.Message }

// Errorf makes an Error.
func Errorf(code Code, format string, args ...any) error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

// CodeOf returns the code of err, or an empty string for an internal error.
func CodeOf(err error) Code {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

// Slug makes a short name that is safe in paths and branch names.
func Slug(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case b.Len() > 0 && !strings.HasSuffix(b.String(), "-"):
			b.WriteByte('-')
		}
		if b.Len() >= 40 {
			break
		}
	}
	if out := strings.Trim(b.String(), "-"); out != "" {
		return out
	}
	return "task"
}
