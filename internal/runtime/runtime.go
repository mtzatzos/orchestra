// Package runtime defines where agents execute.
package runtime

import (
	"context"

	"github.com/mtzatzos/orchestra/internal/domain"
)

// Runtime starts agents in terminals that outlive orc, and talks to them.
//
// An error from a method means that the runtime could not answer. It never
// means that the block is gone: Status reports that.
type Runtime interface {
	// Ping checks that the runtime can be reached.
	Ping(ctx context.Context) error
	// Start runs a program in a new block.
	Start(ctx context.Context, spec StartSpec) (domain.BlockRef, error)
	// Find looks for a block by label, in the places where Start puts the blocks
	// of this tab. It returns nil if there is none.
	Find(ctx context.Context, tab Tab, label string) (*domain.BlockRef, error)
	// Status reports whether the program runs, and its last known signal.
	Status(ctx context.Context, b domain.BlockRef) (Status, error)
	// Say types a message, which can have many lines, and submits it.
	Say(ctx context.Context, b domain.BlockRef, text string) error
	// Press sends key presses, for example "1", "enter" or "ctrl+c".
	Press(ctx context.Context, b domain.BlockRef, keys ...string) error
	// Capture returns the terminal content as "text" or "html".
	Capture(ctx context.Context, b domain.BlockRef, format string) (string, error)
	// Close ends the program and removes the block. A block that is gone is not an error.
	Close(ctx context.Context, b domain.BlockRef) error
	// Signals sends the notifications of all blocks until ctx ends. It
	// reconnects by itself. Signals can be lost while it is disconnected.
	Signals(ctx context.Context) <-chan domain.Signal
}

// StartSpec describes a program to run. No shell interprets Argv.
type StartSpec struct {
	Label string
	Cwd   string
	Argv  []string
	Tab   Tab
}

// Tab says in which tab of the terminal the block goes.
type Tab struct {
	// Session names the session for a new tab. Capital letters make no
	// difference. If there is no such session, the runtime makes it.
	Session string
	// Title names a new tab.
	Title string
	// Blocks are the known blocks of the tab, latest first. The new block goes
	// on the right side of the first one that still exists, and all the panes
	// get the same width. If none exists, the block gets a new tab.
	// A tab stays in its session, also if that is not the one named above.
	Blocks []domain.BlockRef
}

// Status is the condition of a block.
type Status struct {
	Alive bool
	// Signal is the last state that the program reported, or nil.
	Signal *domain.Signal
}
