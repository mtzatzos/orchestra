package cli

import (
	"errors"
	"fmt"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/mtzatzos/orchestra/internal/api"
)

// stopTime is longer than the time in which the server closes its connections.
const stopTime = 20 * time.Second

func stopCommand(c *client) *cobra.Command {
	return &cobra.Command{Use: "stop", Short: "Stop the orc server; the agents continue in Rex", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var server api.Stopping
			err := c.call(cmd.Context(), "POST", "/api/stop", nil, &server)
			if errors.Is(err, syscall.ECONNREFUSED) {
				fmt.Fprintf(cmd.OutOrStdout(), "No orc server runs on %s\n", c.addr)
				return nil
			}
			if err != nil {
				return err
			}
			// After this, "orc serve" can start immediately.
			for end := time.Now().Add(stopTime); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
				if errors.Is(syscall.Kill(server.PID, 0), syscall.ESRCH) {
					fmt.Fprintln(cmd.OutOrStdout(), "The orc server stopped. The agents continue in Rex.")
					return nil
				}
			}
			return fmt.Errorf("the orc server (process %d) did not stop in %s", server.PID, stopTime)
		}}
}
