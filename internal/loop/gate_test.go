package loop

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mtzatzos/orchestra/internal/domain"
	"github.com/mtzatzos/orchestra/internal/mailbox"
	"github.com/mtzatzos/orchestra/internal/store"
	"github.com/mtzatzos/orchestra/internal/workflow"
)

const threeSteps = `
name: three
input: { idea: { type: text } }
steps:
  - { id: plan, model: opus, prompt: "Plan {{input.idea}}", outputs: ["docs/*.md"], gate: human }
  - { id: build, model: sonnet, prompt: Build }
  - { id: polish, prompt: Polish }
`

// task creates a task and returns the IDs of its items.
func (e *env) task(text string) (int64, []int64) {
	e.Helper()
	w, err := workflow.Parse([]byte(text), workflow.Defaults{PermissionMode: "manual", MaxRevisions: 2}, nil)
	if err != nil {
		e.Fatal(err)
	}
	input := map[string]string{}
	for _, i := range w.Inputs {
		input[i.Name] = "a thing"
	}
	task, err := e.store.CreateTask(e.ctx, store.NewTask{Project: "p", Title: "My task", Workflow: w, Input: input, Source: "cli"})
	if err != nil {
		e.Fatal(err)
	}
	return task.ID, e.items(task.ID)
}

func (e *env) items(task int64) (ids []int64) {
	e.Helper()
	items, err := e.store.TaskItems(e.ctx, task)
	if err != nil {
		e.Fatal(err)
	}
	for _, i := range items {
		ids = append(ids, i.ID)
	}
	return ids
}

func (e *env) file(id int64, name, text string) {
	e.Helper()
	path := filepath.Join(e.item(id).Run.Worktree, name)
	os.MkdirAll(filepath.Dir(path), 0o755)
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		e.Fatal(err)
	}
}

// succeed makes the agent of an item end a successful round.
func (e *env) succeed(id int64) {
	e.Helper()
	e.report(id, domain.SignalTurnStarted, "")
	e.result(id, `{"status":"success","summary":"ok"}`)
	e.report(id, domain.SignalTurnEnded, "")
}

// in runs a command in the loop without its goroutine, thus without a race.
func (e *env) in(f func() error) error {
	e.Helper()
	result := make(chan error, 1)
	go func() { result <- f() }()
	select {
	case command := <-e.loop.commands:
		command(e.ctx)
		return <-result
	case err := <-result: // refused before it became a command
		return err
	}
}

func (e *env) must(f func() error) {
	e.Helper()
	if err := e.in(f); err != nil {
		e.Fatal(err)
	}
}

func TestWorkflowWithHumanGate(t *testing.T) {
	e := newEnv(t)
	task, ids := e.task(threeSteps)
	plan, build, polish := ids[0], ids[1], ids[2]
	e.loop.tick(e.ctx)
	e.want(build, domain.ItemBlocked)
	run := e.want(plan, domain.ItemRunning)
	spec := e.block(plan).spec
	if argv := strings.Join(spec.Argv, " "); !strings.Contains(argv, "--model opus") || spec.Tab.Session != "p" || spec.Tab.Title != "Task 1: My task" || len(spec.Tab.Blocks) != 0 {
		t.Errorf("spec %+v", spec)
	}
	if prompt, _ := os.ReadFile(filepath.Join(run.Worktree, ".orchestra", "prompt.md")); !strings.HasPrefix(string(prompt), "Plan a thing") {
		t.Errorf("prompt %s", prompt)
	}

	// The agent writes its result but still works: the round did not end.
	e.report(plan, domain.SignalTurnStarted, "")
	e.file(plan, "docs/plan.md", "# Plan\n")
	e.file(plan, "other.txt", "x\n")
	e.result(plan, `{"status":"success","summary":"planned"}`)
	e.loop.tick(e.ctx)
	e.want(plan, domain.ItemRunning)
	e.report(plan, domain.SignalTurnEnded, "")
	e.want(plan, domain.ItemAwaitingApproval)
	artifacts, _ := e.store.Artifacts(e.ctx, plan, 1)
	changes, _ := e.store.Changes(e.ctx, plan, 1)
	if len(artifacts) != 1 || *artifacts[0].Content != "# Plan\n" || len(changes) != 2 {
		t.Errorf("artifacts %+v changes %+v", artifacts, changes)
	}

	// The end of the agent does not change a round that waits for approval.
	e.report(plan, domain.SignalExited, "")
	e.block(plan).last = nil
	e.loop.tick(e.ctx)
	e.want(plan, domain.ItemAwaitingApproval)

	if err := e.in(func() error { return e.loop.RequestChanges(e.ctx, plan, " ") }); domain.CodeOf(err) != domain.Invalid {
		t.Errorf("changes without a comment: %v", err)
	}
	e.must(func() error { return e.loop.RequestChanges(e.ctx, plan, "Shorter.") })
	run = e.want(plan, domain.ItemRunning)
	if got := e.block(plan).inputs; run.Round != 2 || len(got) != 1 || !strings.Contains(got[0], "review-1.md") {
		t.Errorf("round %d inputs %v", run.Round, got)
	}
	e.loop.tick(e.ctx) // the old "turn ended" is older than the review
	e.want(plan, domain.ItemRunning)
	e.file(plan, "docs/plan.md", "# P\n")
	e.succeed(plan)
	run = e.want(plan, domain.ItemAwaitingApproval)

	// The agent is gone: a new one gets the review, in the same run and tab.
	e.block(plan).alive = false
	e.must(func() error { return e.loop.RequestChanges(e.ctx, plan, "Longer.") })
	next := e.want(plan, domain.ItemRunning)
	if spec := e.block(plan).spec; next.ID != run.ID || next.Block.BlockID == run.Block.BlockID || len(spec.Tab.Blocks) != 1 || !strings.Contains(spec.Argv[len(spec.Argv)-1], "review-2.md") {
		t.Errorf("run %+v spec %+v", next, spec)
	}
	e.succeed(plan)
	e.must(func() error { return e.loop.Approve(e.ctx, plan) })
	if r := e.want(plan, domain.ItemDone); r.Result == nil || r.Result.Summary != "ok" {
		t.Errorf("run %+v", r)
	}

	e.loop.tick(e.ctx)
	second := e.want(build, domain.ItemRunning)
	if second.Worktree != run.Worktree || second.Round != 1 || len(e.block(build).spec.Tab.Blocks) != 1 {
		t.Errorf("run %+v spec %+v", second, e.block(build).spec)
	}
	if _, err := os.Stat(filepath.Join(second.Worktree, "docs/plan.md")); err != nil {
		t.Error("the step does not see the files of the step before")
	}
	e.file(build, "main.go", "package main\n")
	e.succeed(build)
	e.want(build, domain.ItemDone)
	if changes, _ := e.store.Changes(e.ctx, build, 1); len(changes) != 1 || changes[0].Path != "main.go" {
		t.Errorf("changes of the second step %+v", changes)
	}
	e.restart()
	e.loop.tick(e.ctx)
	if err := e.in(func() error { return e.loop.CleanUp(e.ctx, task) }); domain.CodeOf(err) != domain.Conflict {
		t.Errorf("cleaned up a running task: %v", err)
	}
	e.git(second.Worktree, "add", "-A")
	e.git(second.Worktree, "commit", "-q", "-m", "all")
	e.succeed(polish)
	if got, _ := e.store.Task(e.ctx, task); got.State != domain.TaskDone {
		t.Errorf("task %+v", got)
	}
	e.must(func() error { return e.loop.CleanUp(e.ctx, task) })
	if _, err := os.Stat(second.Worktree); !os.IsNotExist(err) || len(e.rt.blocks) != 0 {
		t.Errorf("after the cleanup: %v, %d blocks", err, len(e.rt.blocks))
	}
}

func TestRetryContinuesInTheWorktree(t *testing.T) {
	e := newEnv(t)
	_, ids := e.task(threeSteps)
	e.loop.tick(e.ctx)
	e.file(ids[0], "docs/half.md", "half")
	e.result(ids[0], `{"status":"failed","summary":"no network"}`)
	e.report(ids[0], domain.SignalTurnEnded, "")
	first := e.want(ids[0], domain.ItemFailed)
	e.must(func() error { return e.loop.Retry(e.ctx, ids[0], "haiku") })
	e.loop.tick(e.ctx)
	run := e.want(ids[0], domain.ItemRunning)
	prompt, _ := os.ReadFile(filepath.Join(run.Worktree, ".orchestra", "prompt.md"))
	if run.Worktree != first.Worktree || run.Model != "haiku" || !strings.Contains(string(prompt), "no network") {
		t.Errorf("run %+v prompt %s", run, prompt)
	}
	e.succeed(ids[0])
	run = e.want(ids[0], domain.ItemAwaitingApproval)
	if a, _ := e.store.Artifacts(e.ctx, ids[0], run.Round); len(a) != 1 || a[0].Path != "docs/half.md" {
		t.Errorf("the work of the failed attempt is not part of the step: %+v", a)
	}
}

func TestCancelTask(t *testing.T) {
	e := newEnv(t)
	task, ids := e.task(threeSteps)
	e.loop.tick(e.ctx)
	e.must(func() error { return e.loop.CancelTask(e.ctx, task) })
	for _, id := range ids {
		e.want(id, domain.ItemCancelled)
	}
	if err := e.in(func() error { return e.loop.CancelTask(e.ctx, task) }); domain.CodeOf(err) != domain.Conflict {
		t.Errorf("second cancel: %v", err)
	}
	e.must(func() error { return e.loop.RetryTask(e.ctx, task) })
	e.want(ids[0], domain.ItemQueued)
	e.want(ids[2], domain.ItemBlocked)
}

func TestAsk(t *testing.T) {
	answerDelay = 200 * time.Millisecond
	e := newEnv(t)
	_, ids := e.task(threeSteps)
	plan := ids[0]
	e.loop.tick(e.ctx)
	ask := func() error {
		return e.in(func() error { _, err := e.loop.Ask(e.ctx, plan, "Why?"); return err })
	}
	if err := ask(); domain.CodeOf(err) != domain.Conflict {
		t.Errorf("asked an agent that works: %v", err)
	}
	e.file(plan, "docs/plan.md", "# Plan\n")
	e.succeed(plan)
	question := func(want domain.QuestionState, answer string) {
		t.Helper()
		list, err := e.store.Questions(e.ctx, plan)
		if err != nil || len(list) == 0 {
			t.Fatal(list, err)
		}
		if q := list[len(list)-1]; q.State != want || q.Answer != answer {
			t.Errorf("question %+v, want %s %q", q, want, answer)
		}
	}
	if err := ask(); err != nil {
		t.Fatal(err)
	}
	e.loop.tick(e.ctx) // the signal of the last turn is not the answer
	question(domain.QuestionOpen, "")
	if err := ask(); domain.CodeOf(err) != domain.Conflict {
		t.Errorf("second question: %v", err)
	}
	if err := e.in(func() error { return e.loop.Approve(e.ctx, plan) }); domain.CodeOf(err) != domain.Conflict {
		t.Errorf("approved while the agent answers: %v", err)
	}
	e.report(plan, domain.SignalTurnStarted, "")
	e.report(plan, domain.SignalNeedsInput, domain.InputPermission)
	e.want(plan, domain.ItemAwaitingApproval)
	e.report(plan, domain.SignalTurnStarted, "")
	e.file(plan, ".orchestra/answers/1.md", "Because.\n")
	e.report(plan, domain.SignalTurnEnded, "")
	question(domain.QuestionAnswered, "Because.")
	if r := e.want(plan, domain.ItemAwaitingApproval); r.Round != 1 || r.Result == nil {
		t.Errorf("run %+v", r)
	}

	// An agent that saves its replies does not write a file for the answer.
	reply := mailbox.ReplyFile(e.item(plan).Run.Label)
	e.file(plan, reply, `{"last_assistant_message":"The reply of an earlier turn"}`)
	if err := ask(); err != nil {
		t.Fatal(err)
	}
	e.report(plan, domain.SignalTurnStarted, "")
	e.report(plan, domain.SignalTurnEnded, "")
	question(domain.QuestionOpen, "")
	e.file(plan, reply, `{"last_assistant_message":"- One\n- Two\n"}`)
	e.loop.tick(e.ctx)
	question(domain.QuestionAnswered, "- One\n- Two")

	// The agent changes a file and gives no answer.
	if err := ask(); err != nil {
		t.Fatal(err)
	}
	e.report(plan, domain.SignalTurnStarted, "")
	e.file(plan, "docs/plan.md", "# Other plan\n")
	e.report(plan, domain.SignalTurnEnded, "")
	question(domain.QuestionOpen, "") // the answer can be later than the signal
	time.Sleep(answerDelay)
	e.loop.tick(e.ctx)
	question(domain.QuestionUnanswered, "")
	r := e.want(plan, domain.ItemAwaitingApproval)
	a, _ := e.store.Artifacts(e.ctx, plan, 2)
	if r.Round != 2 || !strings.Contains(r.InputDetail, "changed files") || r.Result == nil || len(a) != 1 || *a[0].Content != "# Other plan\n" {
		t.Errorf("run %+v artifacts %+v", r, a)
	}
	e.must(func() error { return e.loop.Approve(e.ctx, plan) })
}

func TestDeleteTask(t *testing.T) {
	e := newEnv(t)
	task, ids := e.task(conducted)
	kept := e.add("kept")
	del := func(discard bool) error {
		return e.in(func() error { return e.loop.DeleteTask(e.ctx, task, discard) })
	}
	e.loop.tick(e.ctx)
	e.file(ids[0], "a.txt", "work")
	worktree := e.item(ids[0]).Run.Worktree
	e.succeed(ids[0])
	e.loop.tick(e.ctx) // a conductor item refers to the first item
	e.decide(ids[0], `{"decision":"ask_user","question":"q","reason":"r"}`)
	if err := del(true); domain.CodeOf(err) != domain.Conflict {
		t.Errorf("deleted an active task: %v", err)
	}
	e.must(func() error { return e.loop.RequestChanges(e.ctx, ids[0], "note") })
	e.must(func() error { return e.loop.CancelTask(e.ctx, task) })
	if err := del(false); domain.CodeOf(err) != domain.Uncommitted {
		t.Errorf("discarded changes: %v", err)
	}
	if _, err := os.Stat(filepath.Join(worktree, "a.txt")); err != nil {
		t.Error(err)
	}
	branch := e.item(ids[0]).Run.Branch
	if err := del(true); err != nil {
		t.Fatal(err)
	}
	if _, err := e.store.Task(e.ctx, task); domain.CodeOf(err) != domain.NotFound {
		t.Errorf("the task still exists: %v", err)
	}
	if _, err := os.Stat(worktree); !os.IsNotExist(err) || len(e.rt.blocks) != 1 {
		t.Errorf("worktree %v, %d blocks", err, len(e.rt.blocks))
	}
	e.git(e.repo, "rev-parse", "--verify", branch)
	e.want(kept, domain.ItemRunning)
	if err := del(true); domain.CodeOf(err) != domain.NotFound {
		t.Errorf("deleted two times: %v", err)
	}
}

func TestIDsOfDeletedTasksAreNotUsedAgain(t *testing.T) {
	e := newEnv(t)
	item := e.add("one")
	e.must(func() error { return e.loop.Cancel(e.ctx, item) })
	old := e.item(item).TaskID
	e.must(func() error { return e.loop.DeleteTask(e.ctx, old, false) })
	next := e.item(e.add("one"))
	if next.ID <= item || next.TaskID <= old {
		t.Errorf("item %d of task %d after item %d of task %d", next.ID, next.TaskID, item, old)
	}
}
