package rex

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/mtzatzos/orchestra/internal/domain"
	"github.com/mtzatzos/orchestra/internal/runtime"
)

func TestParseEvent(t *testing.T) {
	now := time.Now()
	block := func(name, payload string) string {
		return fmt.Sprintf(`{"type":"session_event","payload":{"session_id":"s","event":{"type":"block_event","payload":{"block_id":"b","name":%q,"payload":%s}}}}`, name, payload)
	}
	status := func(rec string) string {
		return block("program_status_changed", `{"id":"","record":{`+rec+`,"updated_at":"2026-12-28T00:57:21.729808+02:00"},"reason":"report"}`)
	}
	tests := []struct {
		line  string
		kind  domain.SignalKind
		input domain.InputKind
	}{
		{status(`"state":"working"`), domain.SignalTurnStarted, ""},
		{status(`"state":"done"`), domain.SignalTurnEnded, ""},
		{status(`"state":"idle"`), domain.SignalIdle, ""},
		{status(`"state":"new-state"`), domain.SignalIdle, ""},
		{status(`"state":"blocked","kind":"permission","msg":"m"`), domain.SignalNeedsInput, domain.InputPermission},
		{status(`"state":"blocked","kind":"question"`), domain.SignalNeedsInput, domain.InputQuestion},
		{status(`"state":"working","id":"part"`), "", ""},
		{block("child_exited", `{"exit_code":1}`), domain.SignalExited, ""},
		{block("title_changed", `{"title":"x"}`), "", ""},
		{`{"type":"session_event","payload":{"event":{"type":"block_closed","payload":{"block_id":"b"}}}}`, domain.SignalExited, ""},
		{`{"type":"session_destroyed","payload":{"session_id":"s"}}`, "", ""},
		{`not json`, "", ""},
	}
	for _, tt := range tests {
		s := parseEvent([]byte(tt.line), now)
		if s == nil {
			if tt.kind != "" {
				t.Errorf("%s: no signal", tt.line)
			}
			continue
		}
		if s.Kind != tt.kind || s.Input != tt.input || s.BlockID != "b" || s.At.IsZero() {
			t.Errorf("%s: %+v", tt.line, s)
		}
	}
}

func TestClean(t *testing.T) {
	if got := clean(" a\r\nb\rc\td\x1b[A\x03 \n"); got != "a\nb\nc    d[A" {
		t.Errorf("%q", got)
	}
}

// TestIntegration uses the real Rex server and a session of its own.
func TestIntegration(t *testing.T) {
	if _, err := exec.LookPath("rex"); err != nil || os.Getenv("ORCHESTRA_REX_TEST") == "" {
		t.Skip("set ORCHESTRA_REX_TEST=1 to run this test against the Rex server")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	r := New("rex", fmt.Sprintf("orc-test-%d", os.Getpid()), 10*time.Second)
	if b, err := r.Find(ctx, runtime.Tab{}, "x"); err != nil || b != nil {
		t.Fatalf("find without a session: %v %v", b, err)
	}
	b, err := r.Start(ctx, runtime.StartSpec{Label: "x", Cwd: t.TempDir(), Argv: []string{"cat"}})
	if err != nil {
		t.Fatal(err)
	}
	defer exec.Command("rex", "kill", b.SessionID).Run()
	signals := r.Signals(ctx)

	found, err := r.Find(ctx, runtime.Tab{}, "x")
	if err != nil || found == nil || *found != b {
		t.Fatalf("find: %+v %v, want %+v", found, err, b)
	}
	eventually(t, func() bool { s, err := r.Status(ctx, b); return err == nil && s.Alive })
	if err := r.Say(ctx, b, "-first; $HOME\nsecond"); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool {
		out, err := r.Capture(ctx, b, "text")
		return err == nil && strings.Count(out, "-first; $HOME") == 2 && strings.Count(out, "second") == 2
	})
	time.Sleep(time.Second) // let the event stream connect
	if err := r.Press(ctx, b, "ctrl+c"); err != nil {
		t.Fatal(err)
	}
	for s := range signals { // the stream ends with ctx
		if s.BlockID == b.BlockID && s.Kind == domain.SignalExited {
			break
		}
	}
	if ctx.Err() != nil {
		t.Fatal("no exit signal")
	}
	if s, err := r.Status(ctx, b); err != nil || s.Alive {
		t.Errorf("status after exit: %+v %v", s, err)
	}
	for range 2 {
		if err := r.Close(ctx, b); err != nil {
			t.Error(err)
		}
	}
	if s, err := r.Status(ctx, b); err != nil || s.Alive {
		t.Errorf("status after close: %+v %v", s, err)
	}
	if _, err := r.Capture(ctx, b, "text"); domain.CodeOf(err) != domain.NotFound {
		t.Errorf("capture after close: %v", err)
	}
	unreachable := New("/nonexistent/rex", "x", time.Second)
	if _, err := unreachable.Status(ctx, b); err == nil {
		t.Error("an unreachable runtime reported a status")
	}
}

func eventually(t *testing.T, ok func() bool) {
	t.Helper()
	for range 50 {
		if ok() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("the condition did not become true")
}

func TestBorders(t *testing.T) {
	var layout pane
	text := `{"split":{"direction":"horizontal","before":{"block_id":"a"},"after":{"split":{"direction":"horizontal",
		"before":{"block_id":"b"},"after":{"split":{"direction":"horizontal","before":{"block_id":"c"},"after":{"block_id":"d"}}}}}}}`
	if err := json.Unmarshal([]byte(text), &layout); err != nil {
		t.Fatal(err)
	}
	_, got := layout.borders()
	if want := "[{a b 0.25} {b c 0.3333333333333333} {c d 0.5}]"; fmt.Sprint(got) != want {
		t.Errorf("%v, want %s", got, want)
	}
	if err := json.Unmarshal([]byte(strings.Replace(text, "horizontal", "vertical", 1)), &layout); err != nil {
		t.Fatal(err)
	}
	if _, got := layout.borders(); got != nil {
		t.Errorf("changed a tab that the user arranged: %v", got)
	}
}

// TestTabs uses the real Rex server and a session of its own.
func TestTabs(t *testing.T) {
	if _, err := exec.LookPath("rex"); err != nil || os.Getenv("ORCHESTRA_REX_TEST") == "" {
		t.Skip("set ORCHESTRA_REX_TEST=1 to run this test against the Rex server")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	r := New("rex", fmt.Sprintf("orc-test-tabs-%d", os.Getpid()), 10*time.Second)
	tab := runtime.Tab{Title: "Task 1: a\ttitle " + strings.Repeat("x", 200)}
	for i := range 3 {
		b, err := r.Start(ctx, runtime.StartSpec{Label: fmt.Sprint(i), Cwd: t.TempDir(), Argv: []string{"cat"}, Tab: tab})
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			defer exec.Command("rex", "kill", b.SessionID).Run()
		} else if b.WindowID != tab.Blocks[0].WindowID {
			t.Errorf("block %d is in a different tab", i)
		}
		tab.Blocks = append([]domain.BlockRef{b}, tab.Blocks...)
	}
	out, err := r.run(ctx, "", "window", "ls", "-s", tab.Blocks[0].SessionID, "--json")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "Task 1: a title xxx") || strings.Count(string(out), "0.3333333") < 3 {
		t.Errorf("the tab has no title, or the panes are not equal: %s", out)
	}
	// The latest pane is gone: the next one goes beside a pane that exists.
	if err := r.Close(ctx, tab.Blocks[0]); err != nil {
		t.Fatal(err)
	}
	b, err := r.Start(ctx, runtime.StartSpec{Label: "next", Cwd: t.TempDir(), Argv: []string{"cat"}, Tab: tab})
	if err != nil || b.WindowID != tab.Blocks[1].WindowID {
		t.Errorf("block %+v %v", b, err)
	}
}

// TestSessionOfProject uses the real Rex server and sessions of its own.
func TestSessionOfProject(t *testing.T) {
	if _, err := exec.LookPath("rex"); err != nil || os.Getenv("ORCHESTRA_REX_TEST") == "" {
		t.Skip("set ORCHESTRA_REX_TEST=1 to run this test against the Rex server")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	r := New("rex", "", 10*time.Second)
	name := fmt.Sprintf("orc Test project %d", os.Getpid())
	start := func(label string, tab runtime.Tab) domain.BlockRef {
		t.Helper()
		b, err := r.Start(ctx, runtime.StartSpec{Label: label, Cwd: t.TempDir(), Argv: []string{"cat"}, Tab: tab})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	signals := r.Signals(ctx) // before the session exists
	time.Sleep(time.Second)

	// The first task makes the session, and its tab is the only one.
	first := start("a", runtime.Tab{Session: name, Title: "one"})
	defer exec.Command("rex", "kill", first.SessionID).Run()
	if blocks, err := r.blocks(ctx, first.SessionID); err != nil || len(blocks) != 1 || blocks[0].BlockID != first.BlockID {
		t.Errorf("blocks of the new session: %+v %v", blocks, err)
	}
	// The next task uses it, also if the capital letters are different.
	tab := runtime.Tab{Session: strings.ToUpper(name), Title: "two"}
	second := start("b", tab)
	if second.SessionID != first.SessionID || second.WindowID == first.WindowID {
		t.Errorf("second task %+v, first %+v", second, first)
	}
	if b, err := r.Find(ctx, tab, "b"); err != nil || b == nil || *b != second {
		t.Errorf("find: %+v %v", b, err)
	}
	// A task that has a tab stays there, also if it is in a different session.
	moved := runtime.Tab{Session: name + " other", Blocks: []domain.BlockRef{first}}
	if b := start("c", moved); b.SessionID != first.SessionID || b.WindowID != first.WindowID {
		t.Errorf("the task left its tab: %+v", b)
	}
	if b, err := r.Find(ctx, moved, "c"); err != nil || b == nil {
		t.Errorf("find in the old session: %+v %v", b, err)
	}
	if err := r.Press(ctx, second, "ctrl+c"); err != nil {
		t.Fatal(err)
	}
	for {
		select {
		case s := <-signals:
			if s.BlockID == second.BlockID && s.Kind == domain.SignalExited {
				return
			}
		case <-ctx.Done():
			t.Fatal("no signal from a session that is newer than the stream")
		}
	}
}

func TestSessionLabel(t *testing.T) {
	for _, tt := range [][3]string{{"", "orc run", "orc run"}, {"all", "orc run", "all"}, {"", "--json", "json"}, {"", "", "orchestra"}} {
		if got := New("rex", tt[0], time.Second).sessionLabel(runtime.Tab{Session: tt[1]}); got != tt[2] {
			t.Errorf("%q: %q", tt, got)
		}
	}
}
