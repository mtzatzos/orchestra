// Package cli defines the commands of orc. All the commands except serve,
// doctor and version are clients of the HTTP API.
package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/mtzatzos/orchestra/internal/api"
	"github.com/mtzatzos/orchestra/internal/app"
	"github.com/mtzatzos/orchestra/internal/config"
	"github.com/mtzatzos/orchestra/internal/domain"
	"github.com/mtzatzos/orchestra/internal/store"
)

// Version is set by the release build.
var Version = ""

// New makes the root command.
func New() *cobra.Command {
	var (
		cfg  config.Config
		addr string
		c    client
	)
	root := &cobra.Command{
		Use: "orc", Short: "Run Claude Code agents in Rex", SilenceUsage: true,
		PersistentPreRunE: func(*cobra.Command, []string) (err error) {
			if cfg, err = config.Load(); err != nil {
				return err
			}
			if addr != "" {
				cfg.Addr = addr
			}
			c.addr = cfg.Addr
			return nil
		},
	}
	root.PersistentFlags().StringVar(&addr, "addr", "", "address of the orc server (default 127.0.0.1:7433)")
	root.AddCommand(
		serveCommand(&cfg), stopCommand(&c), projectCommand(&c), addCommand(&c), listCommand(&c), showCommand(&c), logsCommand(&c), replyCommand(&c),
		actionCommand(&c, "cancel", "Stop the agent of a work item, or remove the item from the queue"),
		retryCommand(&c), taskCommand(&c), workflowCommand(&c), artifactsCommand(&c),
		actionCommand(&c, "approve", "Approve the round of a work item that waits for approval"), requestChangesCommand(&c), askCommand(&c),
		&cobra.Command{Use: "doctor", Short: "Check the programs that orc needs", Args: cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error {
				return app.Doctor(cmd.Context(), cfg, cmd.OutOrStdout())
			}},
		&cobra.Command{Use: "version", Short: "Print the version", Args: cobra.NoArgs,
			Run: func(cmd *cobra.Command, _ []string) { fmt.Fprintln(cmd.OutOrStdout(), version()) }},
	)
	return root
}

func version() string {
	if Version != "" {
		return Version
	}
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		return info.Main.Version
	}
	return "unknown"
}

func serveCommand(cfg *config.Config) *cobra.Command {
	var tick time.Duration
	var maxConcurrency int
	cmd := &cobra.Command{Use: "serve", Short: "Run the API, the loop and the web UI", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if cmd.Flags().Changed("tick") {
				cfg.TickInterval = tick
			}
			if cmd.Flags().Changed("max-concurrency") {
				cfg.MaxConcurrency = maxConcurrency
			}
			return app.Serve(cmd.Context(), *cfg)
		}}
	cmd.Flags().DurationVar(&tick, "tick", 0, "time between two ticks of the loop (default 5s)")
	cmd.Flags().IntVar(&maxConcurrency, "max-concurrency", 0, "maximum number of agents at the same time (default 2)")
	return cmd
}

func projectCommand(c *client) *cobra.Command {
	project := &cobra.Command{Use: "project", Short: "Manage the registered repositories"}
	var base string
	add := &cobra.Command{Use: "add <name> <repo-path>", Short: "Register a repository", Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			path, err := filepath.Abs(args[1])
			if err != nil {
				return err
			}
			var p domain.Project
			in := map[string]string{"name": args[0], "repo_path": path, "base_branch": base}
			if err := c.call(cmd.Context(), "POST", "/api/projects", in, &p); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Registered %s: %s (%s)\n", p.Name, p.RepoPath, p.BaseBranch)
			return nil
		}}
	add.Flags().StringVar(&base, "base", "main", "branch that the worktrees start from")
	ls := &cobra.Command{Use: "ls", Short: "List the projects", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			projects, err := c.projects(cmd.Context())
			if err != nil {
				return err
			}
			return table(cmd.OutOrStdout(), "NAME\tBASE\tPATH", projects, func(p domain.Project) []any {
				return []any{p.Name, p.BaseBranch, p.RepoPath}
			})
		}}
	rm := &cobra.Command{Use: "rm <name>", Short: "Remove a project that has no active items", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			projects, err := c.projects(cmd.Context())
			if err != nil {
				return err
			}
			for _, p := range projects {
				if p.Name == args[0] {
					return c.call(cmd.Context(), "DELETE", fmt.Sprintf("/api/projects/%d", p.ID), nil, nil)
				}
			}
			return fmt.Errorf("project %q is not registered", args[0])
		}}
	project.AddCommand(add, ls, rm)
	return project
}

func (c *client) projects(ctx context.Context) (out []domain.Project, err error) {
	return out, c.call(ctx, "GET", "/api/projects", nil, &out)
}

func addCommand(c *client) *cobra.Command {
	var in store.NewItem
	var file string
	var asJSON bool
	cmd := &cobra.Command{Use: "add <title>", Short: "Create a work item", Args: cobra.ExactArgs(1),
		Long: "Create a work item. The prompt comes from --prompt, from --file, or from a pipe.",
		RunE: func(cmd *cobra.Command, args []string) error {
			in.Title, in.Source = args[0], "cli"
			var err error
			if in.Prompt, err = readPrompt(cmd, in.Prompt, file); err != nil {
				return err
			}
			if in.Project == "" {
				if in.Project, err = c.projectHere(cmd.Context()); err != nil {
					return err
				}
			}
			var item domain.Item
			if err := c.call(cmd.Context(), "POST", "/api/items", in, &item); err != nil {
				return err
			}
			if asJSON {
				return printJSON(cmd.OutOrStdout(), item)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Created work item %d in %s\n", item.ID, item.Project)
			return nil
		}}
	f := cmd.Flags()
	f.StringVarP(&in.Project, "project", "p", "", "project (default: the project of the current directory)")
	f.StringVar(&in.Prompt, "prompt", "", "text of the prompt")
	f.StringVar(&file, "file", "", "file that contains the prompt")
	f.IntVar(&in.Priority, "priority", 0, "items with a high priority start first")
	f.StringVar(&in.PermissionMode, "permission-mode", "", "permission mode of Claude Code (default: from the server)")
	f.StringVar(&in.Model, "model", "", "model of Claude Code (default: from the server)")
	f.BoolVar(&asJSON, "json", false, "print the item as JSON")
	cmd.MarkFlagsMutuallyExclusive("prompt", "file")
	return cmd
}

func readPrompt(cmd *cobra.Command, prompt, file string) (string, error) {
	if prompt != "" {
		return prompt, nil
	}
	if file != "" {
		text, err := os.ReadFile(file)
		return string(text), err
	}
	if f, ok := cmd.InOrStdin().(*os.File); ok {
		if info, err := f.Stat(); err != nil || info.Mode()&os.ModeCharDevice != 0 {
			return "", errors.New("there is no prompt; use --prompt, --file or a pipe")
		}
	}
	text, err := io.ReadAll(cmd.InOrStdin())
	return string(text), err
}

// projectHere finds the project whose repository contains the current directory.
func (c *client) projectHere(ctx context.Context) (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		return "", err
	}
	projects, err := c.projects(ctx)
	if err != nil {
		return "", err
	}
	name, length := "", 0
	for _, p := range projects {
		root, err := filepath.EvalSymlinks(p.RepoPath)
		if err == nil && (dir == root || strings.HasPrefix(dir, root+"/")) && len(root) > length {
			name, length = p.Name, len(root)
		}
	}
	if name == "" {
		return "", errors.New("the current directory is not in a registered project; use -p <project>")
	}
	return name, nil
}

func listCommand(c *client) *cobra.Command {
	var state, project string
	var asJSON bool
	cmd := &cobra.Command{Use: "ls", Short: "List the work items", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var items []domain.Item
			query := url.Values{"state": {state}, "project": {project}}
			if err := c.call(cmd.Context(), "GET", "/api/items?"+query.Encode(), nil, &items); err != nil {
				return err
			}
			if asJSON {
				return printJSON(cmd.OutOrStdout(), items)
			}
			return table(cmd.OutOrStdout(), "ID\tSTATE\tPROJECT\tTASK\tSTEP\tAGE\tTITLE", items, func(i domain.Item) []any {
				state := string(i.State)
				if i.Run != nil && i.Run.InputKind != "" {
					state += " (" + string(i.Run.InputKind) + ")"
				}
				return []any{i.ID, state, i.Project, i.TaskID, i.StepID, time.Since(i.CreatedAt).Round(time.Second), i.Title}
			})
		}}
	cmd.Flags().StringVar(&state, "state", "", "only items in this state")
	cmd.Flags().StringVarP(&project, "project", "p", "", "only items of this project")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

func showCommand(c *client) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{Use: "show <id>", Short: "Show a work item, its runs and its timeline", Args: cobra.ExactArgs(1),
		RunE: withID(func(cmd *cobra.Command, id int64, _ []string) error {
			var out struct {
				api.ItemDetail
				Events []domain.Event `json:"events"`
			}
			path := fmt.Sprintf("/api/items/%d", id)
			if err := c.call(cmd.Context(), "GET", path, nil, &out.ItemDetail); err != nil {
				return err
			}
			if err := c.call(cmd.Context(), "GET", path+"/events", nil, &out.Events); err != nil {
				return err
			}
			w := cmd.OutOrStdout()
			if asJSON {
				return printJSON(w, out)
			}
			fmt.Fprintf(w, "%d  %s\nState: %s   Project: %s   Task: %d   Step: %s   Priority: %d   Permission mode: %s   Model: %s\n\n%s\n",
				out.ID, out.Title, out.State, out.Project, out.TaskID, out.StepID, out.Priority, out.PermissionMode, cmp.Or(out.Model, "default"), strings.TrimSpace(out.Prompt))
			for _, r := range out.Runs {
				fmt.Fprintf(w, "\nRun %d: %s, round %d\n", r.Attempt, r.State, r.Round)
				for _, line := range [][2]string{{"Waits for", strings.TrimSpace(string(r.InputKind) + "  " + r.InputDetail)}, {"Summary", summary(r)},
					{"Error", r.Error}, {"Branch", r.Branch}, {"Commits", commits(r)}, {"Worktree", r.Worktree}} {
					if line[1] != "" {
						fmt.Fprintf(w, "  %-10s %s\n", line[0], line[1])
					}
				}
			}
			if out.State == domain.ItemAwaitingApproval && out.Run != nil && out.Run.Result != nil {
				for i, q := range out.Run.Result.Questions {
					fmt.Fprintf(w, "\nQuestion %d: %s\n", i+1, q.Question)
					for _, o := range q.Options {
						fmt.Fprintf(w, "  - %s\n", o)
					}
				}
			}
			fmt.Fprintln(w, "\nTimeline")
			for _, e := range out.Events {
				payload := ""
				if len(e.Payload) > 0 {
					var text strings.Builder
					encoder := json.NewEncoder(&text)
					encoder.SetEscapeHTML(false)
					_ = encoder.Encode(e.Payload) // it came from JSON
					payload = strings.TrimSpace(text.String())
				}
				fmt.Fprintf(w, "  %s  %-12s %s\n", e.CreatedAt.Local().Format(time.DateTime), e.Type, payload)
			}
			return nil
		})}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

func summary(r domain.Run) string {
	if r.Result == nil {
		return ""
	}
	return r.Result.Summary
}

func commits(r domain.Run) string {
	if r.Commits == nil {
		return ""
	}
	return strconv.Itoa(*r.Commits)
}

func logsCommand(c *client) *cobra.Command {
	var follow bool
	cmd := &cobra.Command{Use: "logs <id>", Short: "Print the terminal of a work item", Args: cobra.ExactArgs(1),
		RunE: withID(func(cmd *cobra.Command, id int64, _ []string) error {
			path := fmt.Sprintf("/api/items/%d", id)
			last := ""
			for {
				var t api.TerminalContent
				if err := c.call(cmd.Context(), "GET", path+"/terminal", nil, &t); err != nil {
					return err
				}
				if follow && t.Content != last {
					fmt.Fprint(cmd.OutOrStdout(), "\x1b[2J\x1b[H") // clear the screen
				}
				if t.Content != last {
					fmt.Fprint(cmd.OutOrStdout(), t.Content)
				}
				last = t.Content
				if !follow {
					return nil
				}
				var item domain.Item
				if err := c.call(cmd.Context(), "GET", path, nil, &item); err != nil {
					return err
				}
				if item.Run == nil || item.Run.State.Ended() {
					return nil
				}
				select {
				case <-cmd.Context().Done():
					return nil
				case <-time.After(2 * time.Second):
				}
			}
		})}
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "refresh until the run ends")
	return cmd
}

func replyCommand(c *client) *cobra.Command {
	var keys []string
	cmd := &cobra.Command{Use: "reply <id> [text]", Short: "Answer an agent that needs input", Args: cobra.RangeArgs(1, 2),
		Long: `Answer an agent that needs input.

Text goes to the agent as a message. If the agent shows a question or a
permission dialog, the dialog is dismissed first. Thus text never approves a
permission request. To select an option of a dialog, look at it with
"orc logs <id>" and press its key, for example: orc reply 3 --key 1`,
		RunE: withID(func(cmd *cobra.Command, id int64, args []string) error {
			reply := domain.Reply{Keys: keys}
			if len(args) == 1 {
				reply.Text = args[0]
			}
			if err := reply.Validate(); err != nil {
				return err
			}
			return c.call(cmd.Context(), "POST", fmt.Sprintf("/api/items/%d/reply", id), reply, nil)
		})}
	cmd.Flags().StringSliceVar(&keys, "key", nil, "press a key instead: 0-9, enter, escape, up, down, left, right, tab, space (repeatable)")
	return cmd
}

func actionCommand(c *client, name, short string) *cobra.Command {
	return &cobra.Command{Use: name + " <id>", Short: short, Args: cobra.ExactArgs(1),
		RunE: withID(func(cmd *cobra.Command, id int64, _ []string) error {
			return c.call(cmd.Context(), "POST", fmt.Sprintf("/api/items/%d/%s", id, name), nil, nil)
		})}
}

// withID reads the first argument as a work item ID and passes on the others.
func withID(f func(*cobra.Command, int64, []string) error) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		id, err := strconv.ParseInt(args[0], 10, 64)
		if err != nil {
			return fmt.Errorf("%q is not a work item ID", args[0])
		}
		return f(cmd, id, args[1:])
	}
}

func table[T any](w io.Writer, header string, rows []T, cells func(T) []any) error {
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, header)
	for _, r := range rows {
		c := cells(r)
		fmt.Fprintf(tw, strings.Repeat("%v\t", len(c)-1)+"%v\n", c...)
	}
	return tw.Flush()
}

func printJSON(w io.Writer, v any) error {
	e := json.NewEncoder(w)
	e.SetIndent("", "  ")
	return e.Encode(v)
}
