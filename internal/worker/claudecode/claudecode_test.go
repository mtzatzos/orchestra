package claudecode

import (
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
