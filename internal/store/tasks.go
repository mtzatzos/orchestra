package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/mtzatzos/orchestra/internal/domain"
	"github.com/mtzatzos/orchestra/internal/workflow"
)

// NewTask is the input of CreateTask.
type NewTask struct {
	Project  string
	Title    string
	Workflow domain.Workflow
	Input    map[string]string
	Priority int
	Source   string
}

// NewItem is a plain work item: a task with one step.
type NewItem struct {
	Project        string `json:"project"`
	Title          string `json:"title"`
	Prompt         string `json:"prompt"`
	Priority       int    `json:"priority"`
	PermissionMode string `json:"permission_mode"`
	Model          string `json:"model"`
	Source         string `json:"source"`
}

// CreateItem adds a plain work item.
func (s *Store) CreateItem(ctx context.Context, n NewItem) (domain.Item, error) {
	task, err := s.CreateTask(ctx, NewTask{Project: n.Project, Title: n.Title, Priority: n.Priority, Source: n.Source,
		Workflow: workflow.Single(n.PermissionMode, n.Model), Input: map[string]string{"prompt": n.Prompt}})
	if err != nil {
		return domain.Item{}, err
	}
	items, err := s.TaskItems(ctx, task.ID)
	if err != nil {
		return domain.Item{}, err
	}
	return items[0], nil
}

// CreateTask adds a task with a work item for each step. The items that need
// nothing are queued. A for_each step gets its items later.
func (s *Store) CreateTask(ctx context.Context, n NewTask) (domain.Task, error) {
	n.Title = strings.TrimSpace(n.Title)
	if n.Title == "" {
		return domain.Task{}, domain.Errorf(domain.Invalid, "the title is empty")
	}
	if n.Source != "ui" && n.Source != "cli" {
		return domain.Task{}, domain.Errorf(domain.Invalid, `the source must be "ui" or "cli"`)
	}
	for name := range n.Input {
		if !slices.ContainsFunc(n.Workflow.Inputs, func(in domain.Input) bool { return in.Name == name }) {
			return domain.Task{}, domain.Errorf(domain.Invalid, "workflow %s has no input %q", n.Workflow.Name, name)
		}
	}
	for _, in := range n.Workflow.Inputs {
		if strings.TrimSpace(n.Input[in.Name]) == "" {
			return domain.Task{}, domain.Errorf(domain.Invalid, "the %s is empty", in.Name)
		}
	}
	task := domain.Task{Title: n.Title, Workflow: n.Workflow, Input: n.Input}
	snapshot, err := json.Marshal(n.Workflow)
	if err != nil {
		return task, err
	}
	input, err := json.Marshal(n.Input)
	if err != nil {
		return task, err
	}
	err = s.write(ctx, func(t *tx) error {
		err := t.QueryRowContext(ctx, `SELECT id FROM projects WHERE name = ? AND removed_at IS NULL`, n.Project).Scan(&task.ProjectID)
		if errors.Is(err, sql.ErrNoRows) {
			return domain.Errorf(domain.Invalid, "project %q is not registered", n.Project)
		}
		if err != nil {
			return err
		}
		res, err := t.ExecContext(ctx, `INSERT INTO tasks (id, project_id, title, workflow_json, input_json, state, source, created_at, updated_at)
			VALUES (`+nextTaskID+`,?,?,?,?,?,?,?,?)`, task.ProjectID, n.Title, string(snapshot), string(input), domain.TaskRunning, n.Source, stamp(t.now), stamp(t.now))
		if err != nil {
			return err
		}
		if task.ID, err = res.LastInsertId(); err != nil {
			return err
		}
		for i, step := range n.Workflow.Steps {
			item := newItem{task: task, step: step, position: i, kind: domain.KindStep, priority: n.Priority, source: n.Source,
				title: workflow.Render(step.Title, task, 0, domain.Entry{}), prompt: workflow.Render(step.Prompt, task, 0, domain.Entry{})}
			if step.ForEach != nil {
				item.kind, item.title, item.prompt = domain.KindExpand, "Split "+step.ForEach.From, step.Prompt
			}
			if err := t.addItem(item); err != nil {
				return err
			}
		}
		return t.settle(task.ID)
	})
	if err != nil {
		return task, err
	}
	return s.Task(ctx, task.ID)
}

type newItem struct {
	task          domain.Task
	step          domain.Step
	kind          domain.ItemKind
	position      int
	priority      int
	source        string
	title, prompt string
}

// addItem adds an item in the state blocked, or queued if it needs nothing.
func (t *tx) addItem(n newItem) error {
	state := domain.ItemQueued
	if len(n.step.Needs) > 0 {
		state = domain.ItemBlocked
	}
	res, err := t.ExecContext(t.ctx, `INSERT INTO work_items
		(id, task_id, step_id, kind, position, project_id, title, prompt, model, gate, criteria, state, priority, permission_mode, source, created_at, updated_at)
		VALUES (`+nextItemID+`,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		n.task.ID, n.step.ID, n.kind, n.position, n.task.ProjectID, n.title, n.prompt, n.step.Model, n.step.Gate, n.step.Criteria,
		state, n.priority, n.step.PermissionMode, n.source, stamp(t.now), stamp(t.now))
	if err != nil {
		return err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	for _, need := range n.step.Needs {
		if _, err := t.ExecContext(t.ctx, `INSERT OR IGNORE INTO work_item_needs (work_item_id, needs_step) VALUES (?,?)`, id, need); err != nil {
			return err
		}
	}
	return t.event(id, nil, "created", map[string]any{"source": n.source})
}

// ready is true for an item i whose needed steps are all complete.
const ready = `NOT EXISTS (SELECT 1 FROM work_item_needs n JOIN work_items d ON d.task_id = i.task_id AND d.step_id = n.needs_step
	WHERE n.work_item_id = i.id AND d.kind <> 'conductor' AND d.state <> 'done')`

// settle queues the items whose needs are complete, and derives the state of
// the task from its items.
func (t *tx) settle(taskID int64) error {
	ids, err := queryAll(t.ctx, t, scanValue[int64], `SELECT i.id FROM work_items i WHERE i.task_id = ? AND i.state = 'blocked' AND `+ready, taskID)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if _, err := t.ExecContext(t.ctx, `UPDATE work_items SET state = 'queued', updated_at = ? WHERE id = ?`, stamp(t.now), id); err != nil {
			return err
		}
		if err := t.changed(id, false, nil); err != nil {
			return err
		}
	}
	states, err := queryAll(t.ctx, t, scanValue[domain.ItemState], `SELECT state FROM work_items WHERE task_id = ? AND kind <> 'conductor'`, taskID)
	if err != nil {
		return err
	}
	_, err = t.ExecContext(t.ctx, `UPDATE tasks SET state = ?, updated_at = ? WHERE id = ?`, domain.TaskStateOf(states), stamp(t.now), taskID)
	return err
}

const taskQuery = `SELECT t.id, t.project_id, p.name, t.title, t.workflow_json, t.input_json, t.state, t.worktree_path, t.branch,
	t.rex_window_id, t.source, t.created_at, t.updated_at FROM tasks t JOIN projects p ON p.id = t.project_id`

// Tasks lists the tasks, newest first. Empty filters match all tasks.
func (s *Store) Tasks(ctx context.Context, state domain.TaskState, project string) ([]domain.Task, error) {
	return queryAll(ctx, s.db, scanTask, taskQuery+` WHERE (? = '' OR t.state = ?) AND (? = '' OR p.name = ?) ORDER BY t.id DESC`,
		state, state, project, project)
}

// Task finds a task by ID.
func (s *Store) Task(ctx context.Context, id int64) (domain.Task, error) {
	task, err := scanTask(s.db.QueryRowContext(ctx, taskQuery+` WHERE t.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return task, domain.Errorf(domain.NotFound, "task %d does not exist", id)
	}
	return task, err
}

// TaskItems lists the items of a task in pipeline order, with the same
// exceptions as Items.
func (s *Store) TaskItems(ctx context.Context, taskID int64) ([]domain.Item, error) {
	return s.items(ctx, `i.task_id = ? AND i.kind <> 'conductor' AND NOT (i.kind = 'expand' AND i.state = 'done') ORDER BY i.position, i.id`, taskID)
}

// TaskEvents lists the timeline of all the items of a task, oldest first.
func (s *Store) TaskEvents(ctx context.Context, taskID int64) ([]domain.Event, error) {
	return s.events(ctx, `work_item_id IN (SELECT id FROM work_items WHERE task_id = ? AND kind <> 'conductor')`, taskID)
}

// TaskBase gives the tree of the worktree before the first step of a task. It
// is empty if no step started.
func (s *Store) TaskBase(ctx context.Context, taskID int64) (tree string, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT r.base_tree FROM runs r JOIN work_items i ON i.id = r.work_item_id
		WHERE i.task_id = ? AND r.base_tree <> '' ORDER BY r.id LIMIT 1`, taskID).Scan(&tree)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return tree, err
}

// TaskBlocks lists the blocks of a task for one kind of item, latest first.
func (s *Store) TaskBlocks(ctx context.Context, taskID int64, kinds ...domain.ItemKind) ([]domain.BlockRef, error) {
	runs, err := queryAll(ctx, s.db, scanRun, `SELECT `+runColumns+` FROM runs r JOIN work_items i ON i.id = r.work_item_id
		WHERE i.task_id = ? AND r.rex_block_id IS NOT NULL AND instr(?, i.kind) > 0 ORDER BY r.id DESC`, taskID, joinKinds(kinds))
	blocks := []domain.BlockRef{}
	for _, r := range runs {
		if !slices.Contains(blocks, *r.Block) {
			blocks = append(blocks, *r.Block)
		}
	}
	return blocks, err
}

func joinKinds(kinds []domain.ItemKind) string {
	text := make([]string, len(kinds))
	for i, k := range kinds {
		text[i] = string(k)
	}
	return strings.Join(text, " ")
}

// Requeue starts a failed or cancelled item again. The items that were
// cancelled and need its step also come back. An empty model keeps the model.
func (s *Store) Requeue(ctx context.Context, id int64, model string) error {
	return s.write(ctx, func(t *tx) error {
		var task int64
		var step string
		err := t.QueryRowContext(ctx, `SELECT task_id, step_id FROM work_items WHERE id = ?`, id).Scan(&task, &step)
		if errors.Is(err, sql.ErrNoRows) {
			return itemNotFound(id)
		}
		if err != nil {
			return err
		}
		if err := t.requeue(id, model); err != nil {
			return err
		}
		w, err := t.workflow(task)
		if err != nil {
			return err
		}
		for _, other := range w.Steps {
			if !workflow.Ancestors(w, other.ID)[step] {
				continue
			}
			ids, err := queryAll(ctx, t, scanValue[int64], `SELECT id FROM work_items WHERE task_id = ? AND step_id = ? AND kind <> 'conductor' AND state = 'cancelled'`, task, other.ID)
			if err != nil {
				return err
			}
			for _, id := range ids {
				if err := t.requeue(id, ""); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// RequeueTask starts all the failed and cancelled items of a task again.
func (s *Store) RequeueTask(ctx context.Context, taskID int64) error {
	return s.write(ctx, func(t *tx) error {
		ids, err := queryAll(ctx, t, scanValue[int64], `SELECT id FROM work_items WHERE task_id = ? AND kind <> 'conductor' AND state IN ('failed','cancelled') ORDER BY position, id`, taskID)
		if err != nil {
			return err
		}
		if len(ids) == 0 {
			return domain.Errorf(domain.Conflict, "task %d has no failed or cancelled work items", taskID)
		}
		for _, id := range ids {
			if err := t.requeue(id, ""); err != nil {
				return err
			}
		}
		return nil
	})
}

func (t *tx) requeue(id int64, model string) error {
	var removed, isReady bool
	if err := t.QueryRowContext(t.ctx, `SELECT p.removed_at IS NOT NULL, `+ready+` FROM work_items i JOIN projects p ON p.id = i.project_id WHERE i.id = ?`, id).Scan(&removed, &isReady); err != nil {
		return err
	}
	to := domain.ItemBlocked
	if isReady {
		to = domain.ItemQueued
	}
	if err := t.moveItem(id, to); err != nil {
		return err
	}
	if removed {
		return domain.Errorf(domain.Conflict, "the project of this work item was removed")
	}
	payload := map[string]any{}
	if model != "" {
		payload["model"] = model
		if _, err := t.ExecContext(t.ctx, `UPDATE work_items SET model = ? WHERE id = ?`, model, id); err != nil {
			return err
		}
	}
	return t.event(id, nil, "requeued", payload)
}

func (t *tx) workflow(taskID int64) (w domain.Workflow, err error) {
	var text string
	if err = t.QueryRowContext(t.ctx, `SELECT workflow_json FROM tasks WHERE id = ?`, taskID).Scan(&text); err == nil {
		err = json.Unmarshal([]byte(text), &w)
	}
	return w, err
}

// --- rounds ---

func (t *tx) saveSnapshot(run domain.Run, snap domain.Snapshot) error {
	for _, a := range snap.Artifacts {
		if _, err := t.ExecContext(t.ctx, `INSERT INTO artifacts (work_item_id, round, path, sha256, size, content) VALUES (?,?,?,?,?,?)`,
			run.ItemID, run.Round, a.Path, a.SHA256, a.Size, a.Content); err != nil {
			return err
		}
	}
	for _, c := range snap.Changes {
		if _, err := t.ExecContext(t.ctx, `INSERT INTO changes (work_item_id, round, path, status, patch) VALUES (?,?,?,?,?)`,
			run.ItemID, run.Round, c.Path, c.Status, c.Patch); err != nil {
			return err
		}
	}
	return nil
}

// Artifacts lists the artifacts of a round with their content.
func (s *Store) Artifacts(ctx context.Context, itemID int64, round int) ([]domain.Artifact, error) {
	return queryAll(ctx, s.db, scanArtifact, `SELECT id, work_item_id, round, path, sha256, size, content FROM artifacts
		WHERE work_item_id = ? AND round = ? ORDER BY path`, itemID, round)
}

// Artifact finds one artifact of an item, with its content.
func (s *Store) Artifact(ctx context.Context, itemID, id int64) (domain.Artifact, error) {
	a, err := scanArtifact(s.db.QueryRowContext(ctx, `SELECT id, work_item_id, round, path, sha256, size, content FROM artifacts
		WHERE work_item_id = ? AND id = ?`, itemID, id))
	if errors.Is(err, sql.ErrNoRows) {
		return a, domain.Errorf(domain.NotFound, "work item %d has no artifact %d", itemID, id)
	}
	return a, err
}

// Changes lists the code change of a round, file by file.
func (s *Store) Changes(ctx context.Context, itemID int64, round int) ([]domain.FileChange, error) {
	return queryAll(ctx, s.db, func(r scanner) (c domain.FileChange, err error) {
		err = r.Scan(&c.Path, &c.Status, &c.Patch)
		return c, err
	}, `SELECT path, status, patch FROM changes WHERE work_item_id = ? AND round = ? ORDER BY path`, itemID, round)
}

func scanArtifact(r scanner) (a domain.Artifact, err error) {
	err = r.Scan(&a.ID, &a.ItemID, &a.Round, &a.Path, &a.SHA256, &a.Size, &a.Content)
	return a, err
}

func scanTask(r scanner) (t domain.Task, err error) {
	var snapshot, input string
	if err = r.Scan(&t.ID, &t.ProjectID, &t.Project, &t.Title, &snapshot, &input, &t.State, &t.Worktree, &t.Branch,
		&t.WindowID, &t.Source, timeInto{&t.CreatedAt}, timeInto{&t.UpdatedAt}); err != nil {
		return t, err
	}
	err = errors.Join(json.Unmarshal([]byte(snapshot), &t.Workflow), json.Unmarshal([]byte(input), &t.Input))
	return t, err
}

func scanValue[T any](r scanner) (v T, err error) {
	err = r.Scan(&v)
	return v, err
}
