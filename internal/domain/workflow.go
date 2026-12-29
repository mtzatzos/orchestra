package domain

import (
	"strings"
	"time"
)

// Workflow describes how a task is split into steps. In a task it is a
// snapshot with all the defaults filled in.
type Workflow struct {
	Name        string    `json:"name"`
	Description string    `json:"description,omitempty"`
	Inputs      []Input   `json:"inputs"`
	Conductor   Conductor `json:"conductor"`
	Steps       []Step    `json:"steps"`
}

// Input is a value that the user gives when a task is created.
type Input struct {
	Name  string `json:"name"`
	Type  string `json:"type"` // "text" (many lines) or "string"
	Label string `json:"label"`
}

// Conductor configures the agent that reviews steps.
type Conductor struct {
	Model            string `json:"model"`
	MaxRevisions     int    `json:"max_revisions"`
	AnswersQuestions bool   `json:"answers_questions"`
}

// Step is one entry of a workflow.
type Step struct {
	ID             string   `json:"id"`
	Title          string   `json:"title"`
	Prompt         string   `json:"prompt"`
	Needs          []string `json:"needs"`
	Model          string   `json:"model"`
	PermissionMode string   `json:"permission_mode"`
	Outputs        []string `json:"outputs"`
	Gate           Gate     `json:"gate"`
	Criteria       string   `json:"criteria"`
	ForEach        *ForEach `json:"for_each,omitempty"`
}

// ForEach makes one work item for each entry of a file.
type ForEach struct {
	From  string `json:"from"`
	Split string `json:"split"`
	Level int    `json:"level"`
}

// Entry is one element of a split file.
type Entry struct {
	Title string `json:"title"`
	Body  string `json:"body"`
}

// Gate tells who decides if a step is good enough.
type Gate string

const (
	GateNone      Gate = "none"
	GateHuman     Gate = "human"
	GateConductor Gate = "conductor"
)

// StepOf finds a step by ID. It returns nil if there is none.
func (w Workflow) StepOf(id string) *Step {
	for i := range w.Steps {
		if w.Steps[i].ID == id {
			return &w.Steps[i]
		}
	}
	return nil
}

// TaskState is derived from the work items of a task.
type TaskState string

const (
	TaskRunning    TaskState = "running"
	TaskNeedsInput TaskState = "needs_input"
	TaskDone       TaskState = "done"
	TaskFailed     TaskState = "failed"
	TaskCancelled  TaskState = "cancelled"
)

// TaskStates lists all the task states.
var TaskStates = []TaskState{TaskRunning, TaskNeedsInput, TaskDone, TaskFailed, TaskCancelled}

// TaskStateOf derives the state of a task from the states of its items.
func TaskStateOf(items []ItemState) TaskState {
	has := map[ItemState]bool{}
	for _, s := range items {
		has[s] = true
	}
	switch {
	case has[ItemRunning], has[ItemInReview]:
		return TaskRunning
	// The items of a task share a worktree. Thus a queued item cannot start
	// while a different item waits for the user.
	case has[ItemNeedsInput], has[ItemAwaitingApproval]:
		return TaskNeedsInput
	case has[ItemQueued]:
		return TaskRunning
	case has[ItemFailed]:
		return TaskFailed
	case has[ItemCancelled]:
		return TaskCancelled
	case has[ItemBlocked]:
		return TaskRunning
	default:
		return TaskDone
	}
}

// Task is one run of a workflow in one project.
type Task struct {
	ID        int64             `json:"id"`
	ProjectID int64             `json:"project_id"`
	Project   string            `json:"project"`
	Title     string            `json:"title"`
	Workflow  Workflow          `json:"workflow"`
	Input     map[string]string `json:"input"`
	State     TaskState         `json:"state"`
	Worktree  string            `json:"worktree_path"`
	Branch    string            `json:"branch"`
	WindowID  string            `json:"rex_window_id"`
	Source    string            `json:"source"`
	CreatedAt time.Time         `json:"created_at"`
	UpdatedAt time.Time         `json:"updated_at"`
}

// ItemKind tells what a work item is for.
type ItemKind string

const (
	// KindStep: an agent does a step.
	KindStep ItemKind = "step"
	// KindExpand: orc splits a file into the items of a for_each step.
	KindExpand ItemKind = "expand"
	// KindConductor: the conductor makes one decision about a different item.
	KindConductor ItemKind = "conductor"
)

// Artifact is a file that a step declares as an output and that it changed.
type Artifact struct {
	ID     int64  `json:"id"`
	ItemID int64  `json:"work_item_id"`
	Round  int    `json:"round"`
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
	// Content is nil when the file is binary or too large, and in lists.
	Content *string `json:"content"`
}

// FileChange is the code change of one file since the start of a step.
type FileChange struct {
	Path   string `json:"path"`
	Status string `json:"status"` // "added", "modified" or "deleted"
	// Patch is a unified diff. It is nil when the file is binary or too large.
	Patch *string `json:"patch"`
}

// Snapshot is what an agent produced until the end of a round.
type Snapshot struct {
	Commit    string
	Artifacts []Artifact
	Changes   []FileChange
}

// Comment is a remark of a review.
type Comment struct {
	ID     int64 `json:"id"`
	ItemID int64 `json:"work_item_id"`
	Round  int   `json:"round"`
	// Path is empty for a general comment. The lines are 0 for a whole file.
	Path      string       `json:"path"`
	LineStart int          `json:"line_start"`
	LineEnd   int          `json:"line_end"`
	Quote     string       `json:"quote"` // the text of the lines, or the question that a comment without a path answers
	Body      string       `json:"body"`
	Author    string       `json:"author"` // "user" or "conductor"
	State     CommentState `json:"state"`
	// Progress compares a sent comment with the latest round: "addressed",
	// "unchanged" or "outdated". It is empty when that is not known.
	Progress  string    `json:"progress,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// CommentState is the state of a comment.
type CommentState string

const (
	CommentDraft    CommentState = "draft"
	CommentSent     CommentState = "sent"
	CommentResolved CommentState = "resolved"
)

// Question is a question of the user to the agent of a round.
type Question struct {
	ID     int64  `json:"id"`
	ItemID int64  `json:"work_item_id"`
	Body   string `json:"body"`
	Answer string `json:"answer"`
	// Detail describes a dialog that the agent shows before it answers.
	Detail     string        `json:"detail,omitempty"`
	State      QuestionState `json:"state"`
	CreatedAt  time.Time     `json:"created_at"`
	AnsweredAt *time.Time    `json:"answered_at"`
}

// QuestionState is the state of a question.
type QuestionState string

const (
	QuestionOpen       QuestionState = "open"
	QuestionAnswered   QuestionState = "answered"
	QuestionUnanswered QuestionState = "unanswered"
)

// Expansion is the list of work items that a for_each step will get.
type Expansion struct {
	Step string `json:"step"`
	From string `json:"from"`
	// Entries is the list of the user, or the one that the file gives.
	Entries []Entry `json:"entries"`
	Edited  bool    `json:"edited"`
	// Error tells why the file gives no list.
	Error string `json:"error,omitempty"`
}

// Target identifies one thing that the conductor must decide: a finished round
// of an item, or a question of its agent.
type Target struct {
	ItemID int64 `json:"work_item_id"`
	Round  int   `json:"round"`
	// AskedAt is the time of the question. It is zero for a finished round.
	AskedAt time.Time `json:"asked_at"`
}

// TargetOf gives what the conductor can decide about an item at this moment.
func TargetOf(item Item) *Target {
	switch {
	case item.Run == nil:
	case item.Run.State == RunInReview:
		return &Target{ItemID: item.ID, Round: item.Run.Round}
	case item.Run.State == RunNeedsInput && item.Run.InputKind != InputPermission:
		return &Target{ItemID: item.ID, Round: item.Run.Round, AskedAt: item.Run.LastActivityAt}
	}
	return nil
}

// IsQuestion reports whether an agent waits for an answer.
func (t Target) IsQuestion() bool { return !t.AskedAt.IsZero() }

// Same reports whether two targets are the same decision.
func (t Target) Same(o *Target) bool {
	return o != nil && t.ItemID == o.ItemID && t.Round == o.Round && t.AskedAt.Equal(o.AskedAt)
}

// Verdict is the kind of a decision of the conductor.
type Verdict string

const (
	VerdictApprove Verdict = "approve"
	VerdictRevise  Verdict = "revise"
	VerdictReply   Verdict = "reply"
	VerdictAskUser Verdict = "ask_user"
)

// Decision is what the conductor wrote about a target.
type Decision struct {
	Verdict  Verdict `json:"decision"`
	Feedback string  `json:"feedback,omitempty"` // for revise
	Answer   string  `json:"answer,omitempty"`   // for reply
	Question string  `json:"question,omitempty"` // for ask_user
	Reason   string  `json:"reason,omitempty"`
}

// Check returns an error if the decision cannot be applied to a target.
func (d Decision) Check(t Target) error {
	need := func(name, text string) error {
		if strings.TrimSpace(text) == "" {
			return Errorf(Invalid, "the decision %q has no %s", d.Verdict, name)
		}
		return nil
	}
	switch {
	case d.Verdict == VerdictAskUser:
		return need("question", d.Question)
	case d.Verdict == VerdictApprove && !t.IsQuestion():
		return nil
	case d.Verdict == VerdictRevise && !t.IsQuestion():
		return need("feedback", d.Feedback)
	case d.Verdict == VerdictReply && t.IsQuestion():
		return need("answer", d.Answer)
	}
	return Errorf(Invalid, "the decision %q is not possible here", d.Verdict)
}
