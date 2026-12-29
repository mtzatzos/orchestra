// Package claudecode runs Claude Code as an interactive worker.
package claudecode

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/mtzatzos/orchestra/internal/mailbox"
	"github.com/mtzatzos/orchestra/internal/worker"
)

// Worker launches the claude binary.
type Worker struct{ bin string }

var _ worker.Worker = Worker{}

// New makes a worker that uses this binary.
func New(bin string) Worker { return Worker{bin: bin} }

// PermissionModes implements worker.Worker. "manual" asks before risky actions.
func (Worker) PermissionModes() []string {
	return []string{"manual", "acceptEdits", "plan", "auto", "dontAsk", "bypassPermissions"}
}

// Command implements worker.Worker. The mode is always explicit, because the
// settings of the user can contain a default mode that does not ask.
func (w Worker) Command(o worker.LaunchOptions) []string {
	argv := []string{w.bin, "--permission-mode", o.PermissionMode, "--allowedTools=" + edits(mailbox.Writable)}
	if o.Conductor {
		// "dontAsk" refuses what is not permitted, but it lets some shell
		// commands pass. Thus the other tools must not exist at all.
		argv = []string{w.bin, "--permission-mode", "dontAsk", "--strict-mcp-config", "--tools=Read,Glob,Grep,Write",
			"--allowedTools=Read,Glob,Grep," + edits(mailbox.Decidable)}
	}
	if o.ReplyFile != "" {
		argv = append(argv, "--settings", saveReplies(o.ReplyFile))
	}
	if o.Model != "" {
		argv = append(argv, "--model", o.Model)
	}
	return append(argv, o.Message)
}

// saveReplies gives settings with a hook. Claude Code adds them to the settings
// of the user, and gives the hook the last message on stdin.
func saveReplies(file string) string {
	type object = map[string]any
	command := fmt.Sprintf(`f="$CLAUDE_PROJECT_DIR/%s"; mkdir -p "${f%%/*}" && cat > "$f.tmp" && mv "$f.tmp" "$f"`, file)
	hook := object{"hooks": []object{{"type": "command", "command": command}}}
	settings, _ := json.Marshal(object{"hooks": object{"Stop": []object{hook}}}) // strings always have a JSON form
	return string(settings)
}

func edits(patterns []string) string {
	rules := make([]string, len(patterns))
	for i, p := range patterns {
		rules[i] = "Edit(" + p + ")"
	}
	return strings.Join(rules, ",")
}

// DismissKey implements worker.Worker.
func (Worker) DismissKey() string { return "escape" }
