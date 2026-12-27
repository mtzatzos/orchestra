// Package worker defines the agent program that a run launches.
package worker

import "github.com/mtzatzos/orchestra/internal/domain"

// Worker knows how one agent program is started, answered and read.
type Worker interface {
	// PermissionModes lists the permitted modes. The first one asks before risky actions.
	PermissionModes() []string
	// Prepare writes the files that the agent needs into its worktree and
	// removes the result of an earlier start.
	Prepare(dir, prompt string) error
	// PrivatePath is the pattern of those files, for the git exclude file.
	PrivatePath() string
	// Command is the program to launch in the worktree.
	Command(permissionMode string) []string
	// DismissKey closes an open dialog of the agent without a consent.
	DismissKey() string
	// Result reads what the agent reported. It returns nil without an error if
	// there is no report, and an error if the report cannot be used.
	Result(dir string) (*domain.Result, error)
}
