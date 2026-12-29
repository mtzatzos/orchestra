package claudecode

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mtzatzos/orchestra/internal/worker"
)

func TestCommand(t *testing.T) {
	got := strings.Join(New("claude").Command(worker.LaunchOptions{Message: "Go.", PermissionMode: "manual"}), "|")
	if got != "claude|--permission-mode|manual|--allowedTools=Edit(/.orchestra/result.json),Edit(/.orchestra/answers/**)|Go." {
		t.Errorf("%s", got)
	}
	got = strings.Join(New("claude").Command(worker.LaunchOptions{Message: "Go.", PermissionMode: "plan", Model: "opus"}), "|")
	if !strings.HasSuffix(got, "|--model|opus|Go.") {
		t.Errorf("%s", got)
	}
}

func TestConductorCannotChangeFiles(t *testing.T) {
	argv := New("claude").Command(worker.LaunchOptions{Message: "m", Model: "x", PermissionMode: "bypassPermissions", Conductor: true})
	want := []string{"claude", "--permission-mode", "dontAsk", "--strict-mcp-config", "--tools=Read,Glob,Grep,Write",
		"--allowedTools=Read,Glob,Grep,Edit(/.orchestra/conductor/**)", "--model", "x", "m"}
	if !slices.Equal(argv, want) {
		t.Errorf("got %q", argv)
	}
}

// The hook is a shell command, thus the test runs it.
func TestSaveReplies(t *testing.T) {
	argv := New("claude").Command(worker.LaunchOptions{Message: "m", PermissionMode: "manual", ReplyFile: "a/b/orc-run-1.json"})
	var settings struct {
		Hooks map[string][]struct {
			Hooks []struct{ Type, Command string }
		}
	}
	i := slices.Index(argv, "--settings")
	if i < 0 || argv[len(argv)-1] != "m" {
		t.Fatalf("%q", argv)
	}
	if err := json.Unmarshal([]byte(argv[i+1]), &settings); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "with space")
	for _, reply := range []string{`{"last_assistant_message":"first, longer"}`, `{"last_assistant_message":"2"}`} {
		cmd := exec.Command("sh", "-c", settings.Hooks["Stop"][0].Hooks[0].Command)
		cmd.Env = append(os.Environ(), "CLAUDE_PROJECT_DIR="+dir)
		cmd.Stdin = strings.NewReader(reply)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		if got, err := os.ReadFile(filepath.Join(dir, "a/b/orc-run-1.json")); err != nil || string(got) != reply {
			t.Errorf("%q %v", got, err)
		}
	}
}
