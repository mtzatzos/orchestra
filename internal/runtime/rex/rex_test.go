package rex

import (
	"context"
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
		{`not json`, "", ""},
	}
	for _, tt := range tests {
		s, ended := parseEvent([]byte(tt.line), now)
		if ended {
			t.Errorf("%s: ended", tt.line)
		}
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
	if _, ended := parseEvent([]byte(`{"type":"session_destroyed","payload":{"session_id":"s"}}`), now); !ended {
		t.Error("session_destroyed did not end the stream")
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
	if b, err := r.Find(ctx, "x"); err != nil || b != nil {
		t.Fatalf("find without a session: %v %v", b, err)
	}
	b, err := r.Start(ctx, runtime.StartSpec{Label: "x", Cwd: t.TempDir(), Argv: []string{"cat"}})
	if err != nil {
		t.Fatal(err)
	}
	defer exec.Command("rex", "kill", b.SessionID).Run()
	signals := r.Signals(ctx)

	found, err := r.Find(ctx, "x")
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
	select {
	case s := <-signals:
		if s.Kind != domain.SignalExited || s.BlockID != b.BlockID {
			t.Errorf("signal %+v", s)
		}
	case <-time.After(10 * time.Second):
		t.Error("no exit signal")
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
