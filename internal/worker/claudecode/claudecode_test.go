package claudecode

import (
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
