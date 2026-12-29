package cli

import (
	"cmp"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/mtzatzos/orchestra/internal/api"
	"github.com/mtzatzos/orchestra/internal/domain"
	"github.com/mtzatzos/orchestra/internal/workflow"
)

func workflowCommand(c *client) *cobra.Command {
	cmd := &cobra.Command{Use: "workflow", Short: "List and check the workflows"}
	var project string
	ls := &cobra.Command{Use: "ls", Short: "List the workflows of a project", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) (err error) {
			if project == "" {
				if project, err = c.projectHere(cmd.Context()); err != nil {
					return err
				}
			}
			var infos []workflow.Info
			if err := c.call(cmd.Context(), "GET", "/api/workflows?"+url.Values{"project": {project}}.Encode(), nil, &infos); err != nil {
				return err
			}
			return table(cmd.OutOrStdout(), "NAME\tFROM\tSTEPS\tDESCRIPTION", infos, func(i workflow.Info) []any {
				if i.Error != "" {
					return []any{i.Name, i.Origin, "-", "ERROR: " + i.Error}
				}
				return []any{i.Name, i.Origin, len(i.Workflow.Steps), i.Description}
			})
		}}
	ls.Flags().StringVarP(&project, "project", "p", "", "project (default: the project of the current directory)")
	var checkProject string
	validate := &cobra.Command{Use: "validate <file>", Short: "Check a workflow file", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			text, err := os.ReadFile(args[0])
			if err != nil {
				return err
			}
			var w domain.Workflow
			in := map[string]string{"text": string(text), "project": checkProject}
			if err := c.call(cmd.Context(), "POST", "/api/workflows/validate", in, &w); err != nil {
				return fmt.Errorf("%s: %w", args[0], err)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s is correct: workflow %s with %d steps\n", args[0], w.Name, len(w.Steps))
			return nil
		}}
	validate.Flags().StringVarP(&checkProject, "project", "p", "", "also examine the files of this project")
	cmd.AddCommand(ls, validate)
	return cmd
}

func taskCommand(c *client) *cobra.Command {
	cmd := &cobra.Command{Use: "task", Short: "Run workflows"}
	cmd.AddCommand(newTaskCommand(c), listTasksCommand(c), showTaskCommand(c),
		taskAction(c, "cancel", "Cancel a task and all its active work items"),
		taskAction(c, "retry", "Queue the failed and cancelled work items of a task again"),
		taskAction(c, "cleanup", "Close the terminals of an ended task and remove its worktree"),
		deleteTaskCommand(c))
	return cmd
}

func newTaskCommand(c *client) *cobra.Command {
	var in api.NewTask
	var pairs []string
	var asJSON bool
	cmd := &cobra.Command{Use: "new -w <workflow> <title>", Short: "Create a task", Args: cobra.ExactArgs(1),
		Long: "Create a task. Give the inputs of the workflow with --input. One input of the type text can come from a pipe.",
		RunE: func(cmd *cobra.Command, args []string) (err error) {
			in.Title, in.Source, in.Input = args[0], "cli", map[string]string{}
			for _, p := range pairs {
				key, value, ok := strings.Cut(p, "=")
				if !ok {
					return fmt.Errorf("--input %q must have the form key=value", p)
				}
				in.Input[key] = value
			}
			if in.Project == "" {
				if in.Project, err = c.projectHere(cmd.Context()); err != nil {
					return err
				}
			}
			if err := c.inputFromPipe(cmd, &in); err != nil {
				return err
			}
			var task api.TaskDetail
			if err := c.call(cmd.Context(), "POST", "/api/tasks", in, &task); err != nil {
				return err
			}
			if asJSON {
				return printJSON(cmd.OutOrStdout(), task)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Created task %d in %s\n", task.ID, task.Project)
			return nil
		}}
	f := cmd.Flags()
	f.StringVarP(&in.Workflow, "workflow", "w", "", "name of the workflow")
	f.StringVarP(&in.Project, "project", "p", "", "project (default: the project of the current directory)")
	f.StringArrayVar(&pairs, "input", nil, "input of the workflow, as key=value (repeatable)")
	f.IntVar(&in.Priority, "priority", 0, "tasks with a high priority start first")
	f.BoolVar(&asJSON, "json", false, "print the task as JSON")
	cobra.CheckErr(cmd.MarkFlagRequired("workflow"))
	return cmd
}

// inputFromPipe reads the only missing text input from a pipe.
func (c *client) inputFromPipe(cmd *cobra.Command, in *api.NewTask) error {
	var infos []workflow.Info
	if err := c.call(cmd.Context(), "GET", "/api/workflows?"+url.Values{"project": {in.Project}}.Encode(), nil, &infos); err != nil {
		return err
	}
	var missing []string
	for _, i := range infos {
		if i.Name == in.Workflow {
			for _, input := range i.Workflow.Inputs {
				if _, given := in.Input[input.Name]; !given && input.Type == "text" {
					missing = append(missing, input.Name)
				}
			}
		}
	}
	if len(missing) != 1 {
		return nil // the server reports what is not correct
	}
	if f, ok := cmd.InOrStdin().(*os.File); ok {
		if info, err := f.Stat(); err != nil || info.Mode()&os.ModeCharDevice != 0 {
			return fmt.Errorf("the input %s is missing; use --input %s=<text> or a pipe", missing[0], missing[0])
		}
	}
	text, err := io.ReadAll(cmd.InOrStdin())
	in.Input[missing[0]] = string(text)
	return err
}

func listTasksCommand(c *client) *cobra.Command {
	var state, project string
	var asJSON bool
	cmd := &cobra.Command{Use: "ls", Short: "List the tasks", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var tasks []api.TaskDetail
			if err := c.call(cmd.Context(), "GET", "/api/tasks?"+url.Values{"state": {state}, "project": {project}}.Encode(), nil, &tasks); err != nil {
				return err
			}
			if asJSON {
				return printJSON(cmd.OutOrStdout(), tasks)
			}
			return table(cmd.OutOrStdout(), "ID\tSTATE\tWORKFLOW\tPROJECT\tDONE\tAGE\tTITLE", tasks, func(t api.TaskDetail) []any {
				done := 0
				for _, i := range t.Items {
					if i.State == domain.ItemDone {
						done++
					}
				}
				return []any{t.ID, t.State, t.Workflow.Name, t.Project, fmt.Sprintf("%d/%d", done, len(t.Items)), time.Since(t.CreatedAt).Round(time.Second), t.Title}
			})
		}}
	cmd.Flags().StringVar(&state, "state", "", "only tasks in this state")
	cmd.Flags().StringVarP(&project, "project", "p", "", "only tasks of this project")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

func showTaskCommand(c *client) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{Use: "show <id>", Short: "Show a task as a pipeline", Args: cobra.ExactArgs(1),
		RunE: withID(func(cmd *cobra.Command, id int64, _ []string) error {
			var t api.TaskDetail
			if err := c.call(cmd.Context(), "GET", fmt.Sprintf("/api/tasks/%d", id), nil, &t); err != nil {
				return err
			}
			w := cmd.OutOrStdout()
			if asJSON {
				return printJSON(w, t)
			}
			fmt.Fprintf(w, "Task %d  %s\nState: %s   Workflow: %s   Project: %s\n", t.ID, t.Title, t.State, t.Workflow.Name, t.Project)
			if t.Worktree != "" {
				fmt.Fprintf(w, "Branch: %s\nWorktree: %s\n", t.Branch, t.Worktree)
			}
			fmt.Fprintln(w)
			return table(w, "ITEM\tSTEP\tSTATE\tGATE\tMODEL\tROUND\tTITLE", t.Items, func(i domain.Item) []any {
				round := "-"
				if i.Run != nil {
					round = fmt.Sprint(i.Run.Round)
				}
				return []any{i.ID, i.StepID, i.State, i.Gate, cmp.Or(i.Model, "default"), round, i.Title}
			})
		})}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

func taskAction(c *client, name, short string) *cobra.Command {
	return &cobra.Command{Use: name + " <id>", Short: short, Args: cobra.ExactArgs(1),
		RunE: withID(func(cmd *cobra.Command, id int64, _ []string) error {
			return c.call(cmd.Context(), "POST", fmt.Sprintf("/api/tasks/%d/%s", id, name), nil, nil)
		})}
}

func deleteTaskCommand(c *client) *cobra.Command {
	var discard bool
	cmd := &cobra.Command{Use: "delete <id>", Short: "Delete an ended task with its history, terminals and worktree", Args: cobra.ExactArgs(1),
		Long: "Delete a task that is done, failed or cancelled, with its history, terminals and worktree. The branch and its commits stay.\n" +
			"If the worktree has changes that are not committed, the task is not deleted, unless you use --discard.",
		RunE: withID(func(cmd *cobra.Command, id int64, _ []string) error {
			if err := c.call(cmd.Context(), "DELETE", fmt.Sprintf("/api/tasks/%d?discard=%t", id, discard), nil, nil); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Deleted task %d. Its branch stays.\n", id)
			return nil
		})}
	cmd.Flags().BoolVar(&discard, "discard", false, "also discard changes that are not committed")
	return cmd
}

func retryCommand(c *client) *cobra.Command {
	var model string
	cmd := &cobra.Command{Use: "retry <id>", Short: "Queue a failed or cancelled work item again", Args: cobra.ExactArgs(1),
		RunE: withID(func(cmd *cobra.Command, id int64, _ []string) error {
			return c.call(cmd.Context(), "POST", fmt.Sprintf("/api/items/%d/retry", id), map[string]string{"model": model}, nil)
		})}
	cmd.Flags().StringVar(&model, "model", "", "use a different model from now on")
	return cmd
}

func artifactsCommand(c *client) *cobra.Command {
	return &cobra.Command{Use: "artifacts <id>", Short: "List the artifacts and the code change of the latest round of a work item", Args: cobra.ExactArgs(1),
		RunE: withID(func(cmd *cobra.Command, id int64, _ []string) error {
			var artifacts api.RoundArtifacts
			if err := c.call(cmd.Context(), "GET", fmt.Sprintf("/api/items/%d/artifacts", id), nil, &artifacts); err != nil {
				return err
			}
			var changes api.RoundChanges
			if err := c.call(cmd.Context(), "GET", fmt.Sprintf("/api/items/%d/changes", id), nil, &changes); err != nil {
				return err
			}
			w := cmd.OutOrStdout()
			fmt.Fprintf(w, "Round %d\n\n", artifacts.Round)
			if err := table(w, "ARTIFACT\tBYTES", artifacts.Artifacts, func(a domain.Artifact) []any { return []any{a.Path, a.Size} }); err != nil {
				return err
			}
			fmt.Fprintln(w)
			return table(w, "CHANGED FILE\tCHANGE", changes.Files, func(f domain.FileChange) []any { return []any{f.Path, f.Status} })
		})}
}

func requestChangesCommand(c *client) *cobra.Command {
	var comment string
	cmd := &cobra.Command{Use: "request-changes <id> -m <comment>", Short: "Send a round back to the agent with a comment", Args: cobra.ExactArgs(1),
		Long: "Send a round back to the agent. The draft comments that you wrote in the browser are sent too.",
		RunE: withID(func(cmd *cobra.Command, id int64, _ []string) error {
			return c.call(cmd.Context(), "POST", fmt.Sprintf("/api/items/%d/request-changes", id), map[string]string{"comment": comment}, nil)
		})}
	cmd.Flags().StringVarP(&comment, "message", "m", "", "general comment")
	return cmd
}

func askCommand(c *client) *cobra.Command {
	return &cobra.Command{Use: "ask <id> <question>", Short: "Ask the agent of a round that waits for approval, and wait for the answer", Args: cobra.ExactArgs(2),
		RunE: withID(func(cmd *cobra.Command, id int64, args []string) error {
			path := fmt.Sprintf("/api/items/%d/questions", id)
			var asked domain.Question
			if err := c.call(cmd.Context(), "POST", path, map[string]string{"body": args[0]}, &asked); err != nil {
				return err
			}
			shown := ""
			for {
				var questions []domain.Question
				if err := c.call(cmd.Context(), "GET", path, nil, &questions); err != nil {
					return err
				}
				for _, q := range questions {
					switch {
					case q.ID != asked.ID:
					case q.State == domain.QuestionAnswered:
						fmt.Fprintln(cmd.OutOrStdout(), q.Answer)
						return nil
					case q.State == domain.QuestionUnanswered:
						return fmt.Errorf("the agent gave no answer; look at its terminal with: orc logs %d", id)
					case q.Detail != "" && q.Detail != shown:
						shown = q.Detail
						fmt.Fprintf(cmd.ErrOrStderr(), "The agent shows a dialog: %s\nAnswer it with: orc reply %d --key <key>\n", q.Detail, id)
					}
				}
				select {
				case <-cmd.Context().Done():
					return nil
				case <-time.After(time.Second):
				}
			}
		})}
}
