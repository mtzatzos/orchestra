package loop

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mtzatzos/orchestra/internal/domain"
)

const splitWorkflow = `
name: split
steps:
  - { id: plan, prompt: p, outputs: ["changes/*/tasks.md"], gate: human }
  - { id: build, title: "Build {{item.title}}", prompt: "{{item.index}}: {{item.body}}", for_each: { from: "changes/*/tasks.md", split: markdown_sections } }
  - { id: end, prompt: e }
`

func (e *env) titles(task int64) string {
	e.Helper()
	items, err := e.store.TaskItems(e.ctx, task)
	if err != nil {
		e.Fatal(err)
	}
	var out []string
	for _, i := range items {
		out = append(out, i.Title+"="+string(i.State))
	}
	return strings.Join(out, "|")
}

func TestExpansionThatTheUserEdits(t *testing.T) {
	e := newEnv(t)
	// A file of earlier work also matches the pattern.
	os.MkdirAll(filepath.Join(e.repo, "changes", "old"), 0o755)
	os.WriteFile(filepath.Join(e.repo, "changes", "old", "tasks.md"), []byte("## Old\n"), 0o644)
	e.git(e.repo, "add", "-A")
	e.git(e.repo, "commit", "-q", "-m", "old")
	task, ids := e.task(splitWorkflow)
	e.loop.tick(e.ctx)
	e.file(ids[0], "changes/new/tasks.md", "## A\na\n## B\nb\n## C\nc\n")
	e.succeed(ids[0])
	x, err := e.loop.Expansions(e.ctx, ids[0])
	if err != nil || len(x) != 1 || x[0].Edited || len(x[0].Entries) != 3 || x[0].Entries[1] != (domain.Entry{Title: "B", Body: "b"}) {
		t.Fatalf("%+v %v", x, err)
	}
	save := func(step string, entries ...domain.Entry) error {
		return e.in(func() error { return e.loop.SaveExpansion(e.ctx, ids[0], step, entries) })
	}
	if err := save("build", domain.Entry{Title: " "}); domain.CodeOf(err) != domain.Invalid {
		t.Errorf("an entry without a title: %v", err)
	}
	if err := save("end", domain.Entry{Title: "x"}); domain.CodeOf(err) != domain.Invalid {
		t.Errorf("a step without for_each: %v", err)
	}
	if err := save("build", domain.Entry{Title: "Lost"}); err != nil {
		t.Fatal(err)
	}
	// The next round has a new file, thus the old list does not apply.
	e.must(func() error { return e.loop.RequestChanges(e.ctx, ids[0], "again") })
	e.succeed(ids[0])
	if x, _ := e.loop.Expansions(e.ctx, ids[0]); x[0].Edited || len(x[0].Entries) != 3 {
		t.Errorf("%+v", x)
	}
	if err := save("build", domain.Entry{Title: "C", Body: "c"}, domain.Entry{Title: "A2", Body: "{{task.id}}"}); err != nil {
		t.Fatal(err)
	}
	e.must(func() error { return e.loop.Approve(e.ctx, ids[0]) })
	e.loop.tick(e.ctx) // makes the items
	e.loop.tick(e.ctx) // starts the first one
	if got := e.titles(task); got != "plan=done|Build C=running|Build A2=queued|end=blocked" {
		t.Fatal(got)
	}
	ids = e.items(task)
	if i := e.item(ids[2]); i.Prompt != "2: {{task.id}}" {
		t.Errorf("prompt %q", i.Prompt)
	}
	e.succeed(ids[1])
	e.loop.tick(e.ctx)
	e.succeed(ids[2])
	e.loop.tick(e.ctx)
	if got := e.titles(task); got != "plan=done|Build C=done|Build A2=done|end=running" {
		t.Fatal(got)
	}
}

func TestExpansionWithoutAGate(t *testing.T) {
	e := newEnv(t)
	task, ids := e.task(strings.Replace(splitWorkflow, ", gate: human", "", 1))
	e.loop.tick(e.ctx)
	e.succeed(ids[0]) // the agent forgot the file
	e.loop.tick(e.ctx)
	if r := e.want(ids[1], domain.ItemFailed); !strings.Contains(r.Error, "must match one file") {
		t.Errorf("error %q", r.Error)
	}
	e.want(ids[2], domain.ItemBlocked)
	e.file(ids[0], "changes/new/tasks.md", "## A\n")
	e.must(func() error { return e.loop.Retry(e.ctx, ids[1], "") })
	e.loop.tick(e.ctx)
	e.loop.tick(e.ctx)
	if got := e.titles(task); got != "plan=done|Build A=running|end=blocked" {
		t.Fatal(got)
	}
}

func TestEmptyListSkipsTheStep(t *testing.T) {
	e := newEnv(t)
	task, ids := e.task(splitWorkflow)
	e.loop.tick(e.ctx)
	e.file(ids[0], "changes/new/tasks.md", "## A\n")
	e.succeed(ids[0])
	e.must(func() error { return e.loop.SaveExpansion(e.ctx, ids[0], "build", nil) })
	e.must(func() error { return e.loop.Approve(e.ctx, ids[0]) })
	e.loop.tick(e.ctx)
	e.loop.tick(e.ctx)
	if got := e.titles(task); got != "plan=done|end=running" {
		t.Fatal(got)
	}
}
