package loop

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mtzatzos/orchestra/internal/domain"
)

const conducted = `
name: conducted
input: { idea: { type: text } }
conductor: { model: fable, max_revisions: 1, answers_questions: true }
steps:
  - { id: build, prompt: "Build {{input.idea}}", gate: conductor, criteria: Tests pass. }
  - { id: end, prompt: End }
`

// conductor finds the open conductor item for an item.
func (e *env) conductor(id int64) domain.Item {
	e.Helper()
	open, err := e.store.OpenConsultations(e.ctx, id)
	if err != nil || len(open) != 1 {
		e.Fatalf("%d open consultations, want 1 (%v)", len(open), err)
	}
	return open[0]
}

// decide makes the conductor write its decision and end its turn.
func (e *env) decide(id int64, text string) {
	e.Helper()
	c := e.conductor(id)
	e.report(c.ID, domain.SignalTurnStarted, "")
	if text != "" {
		e.file(c.ID, fmt.Sprintf(".orchestra/conductor/%d.json", c.ID), text)
	}
	e.report(c.ID, domain.SignalTurnEnded, "")
	e.want(c.ID, domain.ItemDone)
}

func (e *env) decisions(task int64) string {
	e.Helper()
	events, err := e.store.TaskEvents(e.ctx, task)
	if err != nil {
		e.Fatal(err)
	}
	var out []string
	for _, x := range events {
		if x.Type == "decision" {
			out = append(out, fmt.Sprint(x.Payload["decision"], ":", x.Payload["reason"]))
		}
	}
	return strings.Join(out, "|")
}

func TestConductorReviews(t *testing.T) {
	e := newEnv(t)
	task, ids := e.task(conducted)
	build := ids[0]
	e.loop.tick(e.ctx)
	e.file(build, "a.txt", "bad\n")
	e.succeed(build)
	e.want(build, domain.ItemInReview)
	if err := e.in(func() error { return e.loop.Approve(e.ctx, build) }); domain.CodeOf(err) != domain.Conflict {
		t.Errorf("the user approved a round in review: %v", err)
	}
	e.loop.tick(e.ctx)
	e.loop.tick(e.ctx) // does not ask again
	c := e.conductor(build)
	spec := e.block(c.ID).spec
	argv := strings.Join(spec.Argv, " ")
	if !strings.Contains(argv, "--tools=Read,Glob,Grep,Write ") || !strings.Contains(argv, "dontAsk") || !strings.Contains(argv, "--model fable") || strings.Contains(argv, "result.json") ||
		!strings.HasSuffix(spec.Tab.Title, "conductor") || len(spec.Tab.Blocks) != 0 {
		t.Errorf("spec %+v", spec)
	}
	brief, _ := os.ReadFile(filepath.Join(c.Run.Worktree, fmt.Sprintf(".orchestra/conductor/%d.md", c.ID)))
	diff, _ := os.ReadFile(filepath.Join(c.Run.Worktree, fmt.Sprintf(".orchestra/conductor/%d.diff", c.ID)))
	for _, want := range []string{"a thing", "Tests pass.", "- build (this step)", "added: a.txt", "Step build started", "Report of the agent"} {
		if !strings.Contains(string(brief), want) {
			t.Errorf("the brief has no %q:\n%s", want, brief)
		}
	}
	if !strings.Contains(string(diff), "+bad") {
		t.Errorf("diff %s", diff)
	}

	e.decide(build, `{"decision":"revise","feedback":"Make it good.","reason":"It is bad."}`)
	if r := e.want(build, domain.ItemRunning); r.Round != 2 {
		t.Errorf("round %d", r.Round)
	}
	review, _ := os.ReadFile(filepath.Join(c.Run.Worktree, ".orchestra/review-1.md"))
	if !strings.Contains(string(review), "Make it good.") {
		t.Errorf("review %s", review)
	}
	if list, _ := e.store.Comments(e.ctx, build); len(list) != 1 || list[0].Author != "conductor" {
		t.Errorf("comments %+v", list)
	}

	// The limit is one revision, thus the next one goes to the user.
	e.succeed(build)
	e.loop.tick(e.ctx)
	e.decide(build, `{"decision":"revise","feedback":"Still bad.","reason":"No."}`)
	if r := e.want(build, domain.ItemAwaitingApproval); !strings.Contains(r.InputDetail, "Still bad.") || r.Result == nil {
		t.Errorf("run %+v", r)
	}
	e.must(func() error { return e.loop.RequestChanges(e.ctx, build, "do it") })
	e.succeed(build)
	e.loop.tick(e.ctx)
	e.decide(build, `{"decision":"approve","reason":"Good."}`)
	e.want(build, domain.ItemDone)
	e.loop.tick(e.ctx)
	e.want(ids[1], domain.ItemRunning)
	if got := e.decisions(task); got != "revise:It is bad.|ask_user:No.|approve:Good." {
		t.Error(got)
	}
	journal, _ := os.ReadFile(filepath.Join(c.Run.Worktree, ".orchestra/journal.md"))
	if !strings.Contains(string(journal), "The conductor decided about step build, round 1: revise. It is bad. Make it good.") {
		t.Errorf("journal %s", journal)
	}
}

func TestConductorWithoutAUsableDecision(t *testing.T) {
	for name, text := range map[string]string{
		"missing": "", "invalid JSON": "{", "unknown": `{"decision":"merge"}`, "reply at a gate": `{"decision":"reply","answer":"x"}`, "no feedback": `{"decision":"revise"}`,
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			task, ids := e.task(conducted)
			e.loop.tick(e.ctx)
			e.succeed(ids[0])
			e.loop.tick(e.ctx)
			e.decide(ids[0], text)
			e.want(ids[0], domain.ItemAwaitingApproval)
			if got := e.decisions(task); !strings.HasPrefix(got, "ask_user:") {
				t.Error(got)
			}
			e.must(func() error { return e.loop.Approve(e.ctx, ids[0]) })
		})
	}
}

func TestConductorThatFails(t *testing.T) {
	e := newEnv(t)
	_, ids := e.task(conducted)
	e.loop.tick(e.ctx)
	e.succeed(ids[0])
	e.rt.startErr = os.ErrPermission
	e.loop.tick(e.ctx)
	e.loop.tick(e.ctx)
	if r := e.want(ids[0], domain.ItemAwaitingApproval); !strings.Contains(r.InputDetail, "did not run") {
		t.Errorf("detail %q", r.InputDetail)
	}
}

func TestConductorAnswersAQuestion(t *testing.T) {
	e := newEnv(t)
	e.loop.cfg.MaxConcurrency = 1
	task, ids := e.task(conducted)
	other := e.add("other")
	build := ids[0]
	e.loop.tick(e.ctx)

	// A permission is always for the user.
	e.report(build, domain.SignalTurnStarted, "")
	e.report(build, domain.SignalNeedsInput, domain.InputPermission)
	e.loop.tick(e.ctx)
	if open, _ := e.store.OpenConsultations(e.ctx, build); len(open) != 0 {
		t.Fatal("the conductor got a permission prompt")
	}

	// With one slot, the conductor must start although the agent still lives,
	// and before the other item.
	e.report(build, domain.SignalTurnStarted, "")
	e.report(build, domain.SignalTurnEnded, "")
	e.loop.tick(e.ctx)
	c := e.conductor(build)
	e.want(c.ID, domain.ItemRunning)
	e.want(other, domain.ItemQueued)
	e.decide(build, `{"decision":"reply","answer":"Use blue.","reason":"The idea says so."}`)
	if in := e.block(build).inputs; !slices.Contains(in, "say:Use blue.") {
		t.Errorf("inputs %q", in)
	}
	e.report(build, domain.SignalTurnStarted, "")
	e.want(build, domain.ItemRunning)

	e.report(build, domain.SignalTurnEnded, "")
	e.loop.tick(e.ctx)
	e.decide(build, `{"decision":"ask_user","question":"Which color?","reason":"Not known."}`)
	e.want(build, domain.ItemNeedsInput)
	e.loop.tick(e.ctx)
	if open, _ := e.store.OpenConsultations(e.ctx, build); len(open) != 0 {
		t.Error("the conductor got the same question again")
	}
	if got := e.decisions(task); got != "reply:The idea says so.|ask_user:Not known." {
		t.Error(got)
	}
}

func TestStaleDecisionIsIgnored(t *testing.T) {
	e := newEnv(t)
	_, ids := e.task(conducted)
	build := ids[0]
	e.loop.tick(e.ctx)
	e.report(build, domain.SignalTurnStarted, "")
	e.report(build, domain.SignalTurnEnded, "")
	e.loop.tick(e.ctx)
	// The user answers in the terminal before the conductor does.
	e.report(build, domain.SignalTurnStarted, "")
	e.decide(build, `{"decision":"reply","answer":"late","reason":"r"}`)
	if in := e.block(build).inputs; len(in) != 0 {
		t.Errorf("inputs %q", in)
	}
}

func TestCancelAndRestartWithConductor(t *testing.T) {
	e := newEnv(t)
	task, ids := e.task(conducted)
	e.loop.tick(e.ctx)
	e.succeed(ids[0])
	e.loop.tick(e.ctx)
	c := e.conductor(ids[0])
	e.restart()
	e.loop.tick(e.ctx)
	if again := e.conductor(ids[0]); again.ID != c.ID || again.Run.ID != c.Run.ID {
		t.Errorf("a new conductor started after the restart")
	}
	e.must(func() error { return e.loop.CancelTask(e.ctx, task) })
	e.want(c.ID, domain.ItemCancelled)
	if runs, _ := e.store.LiveRuns(e.ctx); len(runs) != 0 {
		t.Errorf("live runs %+v", runs)
	}
}

func TestConductorThatIsSlow(t *testing.T) {
	e := newEnv(t)
	_, ids := e.task(conducted)
	e.loop.tick(e.ctx)
	e.succeed(ids[0])
	e.loop.tick(e.ctx)
	c := e.conductor(ids[0])
	if err := e.loop.decide(e.ctx, c, "The conductor did not decide in 10 minutes"); err != nil {
		t.Fatal(err)
	}
	if r := e.want(ids[0], domain.ItemAwaitingApproval); !strings.Contains(r.InputDetail, "10 minutes") {
		t.Errorf("detail %q", r.InputDetail)
	}
}
