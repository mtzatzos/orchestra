package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/mtzatzos/orchestra/internal/domain"
)

var ctx = context.Background()

func newStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if _, err := s.AddProject(ctx, "p", "/repo", "main"); err != nil {
		t.Fatal(err)
	}
	return s
}

func add(t *testing.T, s *Store, title string, priority int) domain.Item {
	t.Helper()
	i, err := s.CreateItem(ctx, NewItem{Project: "p", Title: title, Prompt: "do it", Priority: priority, PermissionMode: "manual", Source: "cli"})
	if err != nil {
		t.Fatal(err)
	}
	return i
}

func TestClaimOrderAndLimit(t *testing.T) {
	s := newStore(t)
	low, high, low2 := add(t, s, "low", 0), add(t, s, "high", 5), add(t, s, "low2", 0)
	runs, err := s.Claim(ctx, 2)
	if err != nil || len(runs) != 2 || runs[0].ItemID != high.ID || runs[1].ItemID != low.ID {
		t.Fatalf("runs %+v, err %v", runs, err)
	}
	if runs[0].Label != "orc-run-1" || runs[0].State != domain.RunStarting || runs[0].Attempt != 1 {
		t.Errorf("run %+v", runs[0])
	}
	if runs, _ := s.Claim(ctx, 0); len(runs) != 0 {
		t.Error("claimed without capacity")
	}
	if i, _ := s.Item(ctx, low2.ID); i.State != domain.ItemQueued {
		t.Errorf("state %s", i.State)
	}
}

func TestRunLifecycleWritesEvents(t *testing.T) {
	s := newStore(t)
	var changes []string
	s.OnChange(func(c Change) {
		if c.Event != nil {
			changes = append(changes, c.Event.Type)
		}
	})
	item := add(t, s, "x", 0)
	runs, _ := s.Claim(ctx, 1)
	id := runs[0].ID
	at := time.Now().Add(-time.Minute).UTC().Truncate(time.Microsecond)
	moves := []Move{
		{To: domain.RunRunning, Block: &domain.BlockRef{SessionID: "s", WindowID: "w", BlockID: "b"}},
		{To: domain.RunNeedsInput, Input: domain.InputPermission, Detail: "approve"},
		{To: domain.RunRunning, Turn: true, At: at},
		{To: domain.RunSucceeded, Result: &domain.Result{Status: "success", Summary: "ok"}, Commits: ptr(2)},
	}
	for _, m := range moves {
		if err := s.MoveRun(ctx, id, m); err != nil {
			t.Fatalf("%s: %v", m.To, err)
		}
	}
	got, err := s.Item(ctx, item.ID)
	if err != nil {
		t.Fatal(err)
	}
	r := got.Run
	if got.State != domain.ItemDone || r.Block.BlockID != "b" || *r.Commits != 2 || r.Result.Summary != "ok" ||
		r.InputKind != "" || r.FinishedAt == nil || !r.TurnStartedAt.Equal(at) {
		t.Errorf("item %+v run %+v", got, r)
	}
	want := []string{"created", "claimed", "running", "needs_input", "running", "succeeded"}
	events, _ := s.Events(ctx, item.ID)
	if len(events) != len(want) || len(changes) != len(want) {
		t.Fatalf("events %+v changes %v", events, changes)
	}
	for i := range want {
		if events[i].Type != want[i] || changes[i] != want[i] {
			t.Errorf("event %d: %s / %s, want %s", i, events[i].Type, changes[i], want[i])
		}
	}
	if err := s.MoveRun(ctx, id, Move{To: domain.RunRunning}); domain.CodeOf(err) != domain.Conflict {
		t.Errorf("finished run moved: %v", err)
	}
	if events, _ := s.Events(ctx, item.ID); len(events) != len(want) {
		t.Error("a rejected move wrote an event")
	}
}

func TestRetryMakesNextAttempt(t *testing.T) {
	s := newStore(t)
	item := add(t, s, "x", 0)
	if err := s.Requeue(ctx, item.ID, ""); domain.CodeOf(err) != domain.Conflict {
		t.Errorf("requeue of a queued item: %v", err)
	}
	runs, _ := s.Claim(ctx, 1)
	if err := s.MoveRun(ctx, runs[0].ID, Move{To: domain.RunFailed, Error: "no"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Requeue(ctx, item.ID, ""); err != nil {
		t.Fatal(err)
	}
	runs, _ = s.Claim(ctx, 1)
	if len(runs) != 1 || runs[0].Attempt != 2 {
		t.Errorf("runs %+v", runs)
	}
}

func TestRemoveProject(t *testing.T) {
	s := newStore(t)
	item := add(t, s, "x", 0)
	if err := s.RemoveProject(ctx, 1); domain.CodeOf(err) != domain.Conflict {
		t.Errorf("removed a busy project: %v", err)
	}
	if err := s.CancelQueued(ctx, item.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveProject(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveProject(ctx, 1); domain.CodeOf(err) != domain.NotFound {
		t.Errorf("second removal: %v", err)
	}
	if got, err := s.Item(ctx, item.ID); err != nil || got.Project != "p" {
		t.Errorf("history lost: %+v %v", got, err)
	}
	if err := s.Requeue(ctx, item.ID, ""); domain.CodeOf(err) != domain.Conflict {
		t.Errorf("requeued for a removed project: %v", err)
	}
	if _, err := s.AddProject(ctx, "p", "/other", "main"); err != nil {
		t.Errorf("the name is not free again: %v", err)
	}
}

func TestStalledOncePerQuietPeriod(t *testing.T) {
	s := newStore(t)
	item := add(t, s, "x", 0)
	runs, _ := s.Claim(ctx, 1)
	for range 2 {
		if err := s.MarkStalled(ctx, runs[0]); err != nil {
			t.Fatal(err)
		}
	}
	if events, _ := s.Events(ctx, item.ID); len(events) != 3 {
		t.Errorf("events %+v", events)
	}
}

func TestReopenKeepsData(t *testing.T) {
	path := filepath.Join(t.TempDir(), "with space?.db")
	for i := range 2 {
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			_, err = s.AddProject(ctx, "p", "/r", "main")
		} else if ps, _ := s.Projects(ctx); len(ps) != 1 {
			t.Errorf("projects %+v", ps)
		}
		if err != nil {
			t.Fatal(err)
		}
		s.Close()
	}
}
