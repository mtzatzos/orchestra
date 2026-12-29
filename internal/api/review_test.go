package api

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/mtzatzos/orchestra/internal/domain"
	"github.com/mtzatzos/orchestra/internal/store"
	"github.com/mtzatzos/orchestra/internal/workflow"
)

func TestReviewRoutes(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	control := &fakeControl{}
	srv := httptest.NewServer(New(s, control, workflow.Library{}, fstest.MapFS{}).Handler(control))
	t.Cleanup(func() { srv.Close(); s.Close() })
	s.AddProject(ctx, "p", "/repo", "main")
	if _, err := s.CreateItem(ctx, store.NewItem{Project: "p", Title: "t", Prompt: "x", PermissionMode: "manual", Source: "ui"}); err != nil {
		t.Fatal(err)
	}
	runs, _ := s.Claim(ctx, 1)
	snap := func(text string) *domain.Snapshot {
		patch := "@@ -0,0 +1,1 @@\n+" + text + "\n"
		return &domain.Snapshot{Artifacts: []domain.Artifact{{Path: "a.md", SHA256: text, Content: &text}}, Changes: []domain.FileChange{{Path: "a.md", Status: "added", Patch: &patch}}}
	}
	move := func(m store.Move) {
		t.Helper()
		if err := s.MoveRun(ctx, runs[0].ID, m); err != nil {
			t.Fatal(err)
		}
	}
	type step struct {
		method, path, body string
		code               int
		contains           string
	}
	check := func(steps ...step) {
		t.Helper()
		for _, s := range steps {
			if code, out := call(t, srv, s.method, s.path, s.body); code != s.code || !strings.Contains(out, s.contains) {
				t.Errorf("%s %s %s: %d %s", s.method, s.path, s.body, code, out)
			}
		}
	}
	move(store.Move{To: domain.RunRunning})
	check(step{"POST", "/api/items/1/comments", `{"body":"x"}`, 409, "approval"})
	move(store.Move{To: domain.RunAwaitingApproval, Snapshot: snap("one\ntwo\n"), Result: &domain.Result{Status: "success",
		Questions: []domain.OpenQuestion{{Question: "Which seed?", Options: []string{"42", "7"}}}}})
	check(
		step{"GET", "/api/items/1", "", 200, `"questions":[{"question":"Which seed?","options":["42","7"]}]`},
		step{"PUT", "/api/items/1/answer", `{"question":"Other?","answer":"42"}`, 400, "did not ask"},
		step{"PUT", "/api/items/1/answer", `{"question":"Which seed?","answer":"42"}`, 200, "ok"},
		step{"PUT", "/api/items/1/answer", `{"question":"Which seed?","answer":"my own"}`, 200, "ok"},
	)
	if list, err := s.Drafts(ctx, 1); err != nil || len(list) != 1 || list[0].Body != "my own" || list[0].Quote != "Which seed?" {
		t.Errorf("one answer for each question: %+v %v", list, err)
	}
	check(
		step{"PUT", "/api/items/1/answer", `{"question":"Which seed?","answer":" "}`, 200, "ok"},
		step{"GET", "/api/items/1/comments", "", 200, "[]"},
		step{"GET", "/api/items/1/artifacts/1?diff=prev", "", 200, `+one`},
		step{"POST", "/api/items/1/comments", `{"path":"a.md","line_start":2,"line_end":2,"body":"why"}`, 200, `"quote":"two"`},
		step{"POST", "/api/items/1/comments", `{"path":"a.md","line_start":1,"line_end":1,"body":"ok"}`, 200, `"state":"draft"`},
		step{"POST", "/api/items/1/comments", `{"path":"a.md","line_start":3,"line_end":3,"body":"x"}`, 400, "no line 3"},
		step{"POST", "/api/items/1/comments", `{"body":" "}`, 400, "empty"},
		step{"POST", "/api/items/1/comments", `{"body":"bye"}`, 200, `"id":3`},
		step{"PATCH", "/api/comments/1", `{"body":"why?"}`, 200, `"body":"why?"`},
		step{"PATCH", "/api/comments/1", `{"state":"resolved"}`, 409, "sent"},
		step{"PATCH", "/api/comments/1", `{"state":"sent"}`, 400, "resolved"},
		step{"DELETE", "/api/comments/3", "", 200, "ok"},
		step{"DELETE", "/api/comments/3", "", 404, "does not exist"},
		step{"POST", "/api/items/1/questions", `{"body":"q"}`, 200, `"state":"open"`},
		step{"GET", "/api/items/1/questions", "", 200, "[]"},
	)
	drafts, _ := s.Drafts(ctx, 1)
	if err := s.SendReview(ctx, runs[0].ID, drafts, store.Move{To: domain.RunRunning}); err != nil {
		t.Fatal(err)
	}
	if code, out := call(t, srv, "GET", "/api/items/1/comments", ""); code != 200 || strings.Contains(out, "progress") {
		t.Errorf("progress before the round ended: %s", out)
	}
	move(store.Move{To: domain.RunAwaitingApproval, Snapshot: snap("one\n2\n")})
	check(
		step{"GET", "/api/items/1/comments", "", 200, `"progress":"addressed"`},
		step{"GET", "/api/items/1/comments", "", 200, `"progress":"unchanged"`},
		step{"GET", "/api/items/1/artifacts/2?diff=prev", "", 200, `-two\n+2`},
		step{"GET", "/api/items/1/artifacts/2?diff=prev", "", 200, `"patch_since":1`},
		step{"PATCH", "/api/comments/1", `{"state":"resolved"}`, 200, `"state":"resolved"`},
		step{"DELETE", "/api/comments/1", "", 409, "draft"},
	)
}

func TestStopAndDeleteRoutes(t *testing.T) {
	s, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	control := &fakeControl{}
	server := New(s, control, workflow.Library{}, fstest.MapFS{})
	srv := httptest.NewServer(server.Handler(control))
	t.Cleanup(func() { srv.Close(); s.Close() })
	if code, out := call(t, srv, "DELETE", "/api/tasks/1", ""); code != 409 || !strings.Contains(out, `"uncommitted"`) {
		t.Errorf("%d %s", code, out)
	}
	if code, out := call(t, srv, "DELETE", "/api/tasks/1?discard=true", ""); code != 200 {
		t.Errorf("%d %s", code, out)
	}
	for range 2 { // the second request must not fail
		if code, out := call(t, srv, "POST", "/api/stop", ""); code != 200 || !strings.Contains(out, "pid") {
			t.Errorf("%d %s", code, out)
		}
	}
	select {
	case <-server.StopRequested():
	default:
		t.Error("no stop was requested")
	}
}
