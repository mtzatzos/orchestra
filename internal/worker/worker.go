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
	// ReplyFile is a file in the worktree. At the end of each turn, the program
	// saves a JSON object there, with the last message of the agent in
	// "last_assistant_message". Empty: the replies are not saved.
	ReplyFile string
	// Conductor is true for an agent that only makes a decision. It can read
	// everything, and it can write only the files that orc reads the decision
	// from. It never asks for a permission. PermissionMode has no effect.
	Conductor bool
}
