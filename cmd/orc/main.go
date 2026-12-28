// Command orc runs Claude Code agents in Rex and tracks their work.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/mtzatzos/orchestra/internal/cli"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := cli.New().ExecuteContext(ctx); err != nil {
		os.Exit(1)
	}
}
