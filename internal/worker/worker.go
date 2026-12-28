// Package worker defines the agent program that a run launches.
package worker

// Worker knows how one agent program is started and answered. The files that
// orc exchanges with the agent are in package mailbox.
type Worker interface {
	// PermissionModes lists the permitted modes. The first one asks before risky actions.
	PermissionModes() []string
	// Command is the program to launch in the worktree.
	Command(o LaunchOptions) []string
	// DismissKey closes an open dialog of the agent without a consent.
	DismissKey() string
}

// LaunchOptions describe one agent.
type LaunchOptions struct {
	Message        string // the first message to the agent
	PermissionMode string
	Model          string // empty: the default of the program
}
