package store

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/mtzatzos/orchestra/internal/domain"
	"github.com/mtzatzos/orchestra/internal/workflow"
)

// TestMigrationOfFirstVersion opens a database that the first version made.
func TestMigrationOfFirstVersion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "orchestra.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	schema, _ := migrations.ReadFile("migrations/001_init.sql")
	const at = "2026-12-28T10:00:00.000000Z"
	for _, q := range []string{string(schema), "PRAGMA user_version = 1",
		`INSERT INTO projects VALUES (1, 'p', '/repo', 'main', '` + at + `', NULL)`,
		`INSERT INTO work_items VALUES (4, 1, 'Old "one"', 'do {{it}}', 'needs_input', 2, 'plan', 'ui', '` + at + `', '` + at + `')`,
		`INSERT INTO work_items VALUES (5, 1, 'waiting', 'x', 'queued', 0, 'manual', 'cli', '` + at + `', '` + at + `')`,
		`INSERT INTO runs (id, work_item_id, attempt, state, worktree_path, branch, started_at, last_activity_at, needs_input_kind) VALUES (9, 4, 1, 'needs_input', '/wt/4-1', 'orc/4-old', '` + at + `', '` + at + `', 'message')`,
		`INSERT INTO events (work_item_id, run_id, type, created_at) VALUES (4, 9, 'claimed', '` + at + `')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	db.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := os.Stat(path + ".v1.bak"); err != nil {
		t.Errorf("no backup: %v", err)
	}
	task, err := s.Task(ctx, 4)
	if err != nil || task.State != domain.TaskNeedsInput || task.Worktree != "/wt/4-1" || task.Branch != "orc/4-old" || task.Workflow.Name != "single" {
		t.Errorf("task %+v %v", task, err)
	}
	step := task.Workflow.StepOf("main")
	if step == nil || step.PermissionMode != "plan" || workflow.Render(step.Prompt, task, 0, domain.Entry{}) != "do {{it}}" {
		t.Errorf("step %+v", step)
	}
	item, err := s.Item(ctx, 4)
	if err != nil || item.TaskID != 4 || item.State != domain.ItemNeedsInput || item.Run == nil || item.Run.Round != 1 {
		t.Errorf("item %+v %v", item, err)
	}
	if events, _ := s.Events(ctx, 4); len(events) != 1 {
		t.Errorf("events %+v", events)
	}
	if err := s.MoveRun(ctx, 9, Move{To: domain.RunRunning}); err != nil {
		t.Error(err)
	}
	if runs, err := s.Claim(ctx, 1); err != nil || len(runs) != 1 || runs[0].ItemID != 5 {
		t.Errorf("claim %+v %v", runs, err)
	}
	if _, err := s.db.Exec(`INSERT INTO events (work_item_id, type, created_at) VALUES (99, 'x', '')`); err == nil {
		t.Error("the foreign keys are off after the migration")
	}
}

func pipeline(t *testing.T, s *Store, needs map[string][]string, order ...string) domain.Task {
	t.Helper()
	w := domain.Workflow{Name: "w"}
	for _, id := range order {
		w.Steps = append(w.Steps, domain.Step{ID: id, Title: id, Prompt: "p", Needs: needs[id], PermissionMode: "manual", Gate: domain.GateNone})
	}
	task, err := s.CreateTask(ctx, NewTask{Project: "p", Title: "t", Workflow: w, Source: "cli"})
	if err != nil {
		t.Fatal(err)
	}
	return task
}

// states gives the states of the items of a task in pipeline order.
func states(t *testing.T, s *Store, task int64) (out string) {
	t.Helper()
	items, err := s.TaskItems(ctx, task)
	if err != nil {
		t.Fatal(err)
	}
	for _, i := range items {
		out += string(i.State) + " "
	}
	got, _ := s.Task(ctx, task)
	return out + "=> " + string(got.State)
}

func TestPipeline(t *testing.T) {
	s := newStore(t)
	task := pipeline(t, s, map[string][]string{"c": {"a"}, "d": {"b", "c"}}, "a", "b", "c", "d")
	check := func(want string) {
		t.Helper()
		if got := states(t, s, task.ID); got != want {
			t.Fatalf("got  %s\nwant %s", got, want)
		}
	}
	next := func() domain.Run {
		t.Helper()
		runs, err := s.Claim(ctx, 5)
		if err != nil || len(runs) != 1 {
			t.Fatalf("one item of a task must run at a time: %+v %v", runs, err)
		}
		return runs[0]
	}
	end := func(r domain.Run, to domain.RunState) {
		t.Helper()
		if err := s.MoveRun(ctx, r.ID, Move{To: to}); err != nil {
			t.Fatal(err)
		}
	}
	check("queued queued blocked blocked => running")
	a := next()
	check("running queued blocked blocked => running")
	end(a, domain.RunRunning)
	end(a, domain.RunAwaitingApproval)
	check("awaiting_approval queued blocked blocked => needs_input")
	if runs, _ := s.Claim(ctx, 5); len(runs) != 0 {
		t.Error("an item started in the worktree of a gate that is open")
	}
	if n, _ := s.BusySlots(ctx); n != 0 {
		t.Errorf("a gate occupies %d slots", n)
	}
	end(a, domain.RunSucceeded)
	check("done queued queued blocked => running")
	end(next(), domain.RunFailed)
	check("done failed queued blocked => running")
	end(next(), domain.RunSucceeded)
	check("done failed done blocked => failed")
	items, _ := s.TaskItems(ctx, task.ID)
	if err := s.Requeue(ctx, items[1].ID, "opus"); err != nil {
		t.Fatal(err)
	}
	b := next()
	if b.Model != "opus" || b.Attempt != 2 {
		t.Errorf("run %+v", b)
	}
	end(b, domain.RunCancelled)
	if err := s.CancelQueued(ctx, items[3].ID); err != nil {
		t.Fatal(err)
	}
	check("done cancelled done cancelled => cancelled")
	if err := s.Requeue(ctx, items[1].ID, ""); err != nil {
		t.Fatal(err)
	}
	check("done queued done blocked => running")
	end(next(), domain.RunSucceeded)
	end(next(), domain.RunSucceeded)
	check("done done done done => done")
}

func TestCreateTaskChecksInput(t *testing.T) {
	s := newStore(t)
	w := workflow.Single("manual", "")
	for _, input := range []map[string]string{nil, {"prompt": " "}, {"prompt": "x", "other": "y"}} {
		if _, err := s.CreateTask(ctx, NewTask{Project: "p", Title: "t", Workflow: w, Input: input, Source: "cli"}); domain.CodeOf(err) != domain.Invalid {
			t.Errorf("%v: %v", input, err)
		}
	}
}
