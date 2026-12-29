// Package store keeps all the durable state in SQLite. Each method is one
// transaction: a state change and its timeline event are written together, and
// the state machine in package domain is always obeyed.
package store

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"strings"
	"time"

	_ "modernc.org/sqlite" // the "sqlite" driver

	"github.com/mtzatzos/orchestra/internal/domain"
)

//go:embed migrations/*.sql
var migrations embed.FS

// timeFormat has a fixed width, thus text order is time order.
const timeFormat = "2006-01-02T15:04:05.000000Z"

// Change tells a listener what a committed transaction changed.
type Change struct {
	TaskID  int64
	ItemID  int64
	Created bool          // the item is new
	Deleted bool          // the task is gone; only TaskID is set
	Event   *domain.Event // nil if there is no timeline event
	// Comment and Question are set, alone, when one of them changed.
	Comment  *domain.Comment
	Question *domain.Question
}

// Store is the SQLite database.
type Store struct {
	db       *sql.DB
	path     string
	onChange func(Change)
}

// Open opens the database file and applies the migrations. The path ":memory:"
// gives a private database for tests.
func Open(path string) (*Store, error) {
	pragmas := "?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_txlock=immediate"
	dsn := path + pragmas
	if path != ":memory:" {
		dsn = "file:" + (&url.URL{Path: path}).EscapedPath() + pragmas
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// One connection makes all access serial. The volume of data is small.
	db.SetMaxOpenConns(1)
	s := &Store{db: db, path: path, onChange: func(Change) {}}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, fmt.Errorf("open database %s: %w", path, err)
	}
	return s, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// OnChange sets the listener that is called after each commit that changes
// a work item or adds a timeline event. Call it before other goroutines use the store.
func (s *Store) OnChange(f func(Change)) { s.onChange = f }

func (s *Store) migrate() error {
	files, err := fs.Glob(migrations, "migrations/*.sql")
	if err != nil {
		return err
	}
	var version int
	if err := s.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if version > len(files) {
		return fmt.Errorf("the database has version %d, but this orc knows only version %d; use a newer orc", version, len(files))
	}
	if version == len(files) {
		return nil
	}
	if err := s.backup(version); err != nil {
		return fmt.Errorf("cannot make a backup before the migration: %w", err)
	}
	// A migration can replace a table that others refer to.
	if _, err := s.db.Exec("PRAGMA foreign_keys = OFF"); err != nil {
		return err
	}
	for i := version; i < len(files); i++ {
		text, err := migrations.ReadFile(files[i])
		if err != nil {
			return err
		}
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		if _, err = tx.Exec(string(text)); err == nil {
			_, err = tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", i+1))
		}
		if err == nil {
			err = checkForeignKeys(tx)
		}
		if err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %s: %w", files[i], err)
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	_, err = s.db.Exec("PRAGMA foreign_keys = ON")
	return err
}

// backup copies a database file with data to "<file>.v<version>.bak".
func (s *Store) backup(version int) error {
	if version == 0 || s.path == ":memory:" {
		return nil
	}
	target := fmt.Sprintf("%s.v%d.bak", s.path, version)
	if _, err := os.Stat(target); err == nil {
		return nil // an earlier migration failed after the backup
	}
	_, err := s.db.Exec("VACUUM INTO ?", target)
	return err
}

func checkForeignKeys(tx *sql.Tx) error {
	rows, err := tx.Query("PRAGMA foreign_key_check")
	if err != nil {
		return err
	}
	defer rows.Close()
	if rows.Next() {
		return errors.New("the data has a reference to a row that does not exist")
	}
	return rows.Err()
}

// tx is one write transaction. It collects the changes to announce.
type tx struct {
	*sql.Tx
	ctx     context.Context
	now     time.Time
	changes []Change
}

func (s *Store) write(ctx context.Context, f func(*tx) error) error {
	sqlTx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer sqlTx.Rollback()
	t := &tx{Tx: sqlTx, ctx: ctx, now: time.Now().UTC().Truncate(time.Microsecond)}
	if err := f(t); err != nil {
		return err
	}
	if err := sqlTx.Commit(); err != nil {
		return err
	}
	for _, c := range t.changes {
		s.onChange(c)
	}
	return nil
}

func (t *tx) event(itemID int64, runID *int64, typ string, payload map[string]any) error {
	if payload == nil {
		payload = map[string]any{}
	}
	text, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	res, err := t.ExecContext(t.ctx, `INSERT INTO events (work_item_id, run_id, type, payload, created_at) VALUES (?,?,?,?,?)`,
		itemID, runID, typ, string(text), stamp(t.now))
	if err != nil {
		return err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	return t.changed(itemID, typ == "created", &domain.Event{ID: id, ItemID: itemID, RunID: runID, Type: typ, Payload: payload, CreatedAt: t.now})
}

// changed announces an item after the commit.
func (t *tx) changed(itemID int64, created bool, e *domain.Event) error {
	c := Change{ItemID: itemID, Created: created, Event: e}
	err := t.QueryRowContext(t.ctx, `SELECT task_id FROM work_items WHERE id = ?`, itemID).Scan(&c.TaskID)
	t.changes = append(t.changes, c)
	return err
}

// moveItem changes the state of an item, and then of the other items and the
// task that depend on it.
func (t *tx) moveItem(id int64, to domain.ItemState) error {
	var from domain.ItemState
	var task int64
	err := t.QueryRowContext(t.ctx, `SELECT state, task_id FROM work_items WHERE id = ?`, id).Scan(&from, &task)
	if errors.Is(err, sql.ErrNoRows) {
		return itemNotFound(id)
	}
	if err != nil {
		return err
	}
	if err := domain.CheckItemMove(from, to); err != nil {
		return err
	}
	if _, err := t.ExecContext(t.ctx, `UPDATE work_items SET state = ?, updated_at = ? WHERE id = ?`, to, stamp(t.now), id); err != nil {
		return err
	}
	return t.settle(task)
}

// --- projects ---

const projectColumns = `id, name, repo_path, base_branch, created_at`

// AddProject registers a repository.
func (s *Store) AddProject(ctx context.Context, name, repoPath, baseBranch string) (domain.Project, error) {
	p := domain.Project{Name: name, RepoPath: repoPath, BaseBranch: baseBranch}
	err := s.write(ctx, func(t *tx) error {
		p.CreatedAt = t.now
		res, err := t.ExecContext(ctx, `INSERT INTO projects (name, repo_path, base_branch, created_at) VALUES (?,?,?,?)`,
			name, repoPath, baseBranch, stamp(t.now))
		if err != nil {
			if strings.Contains(err.Error(), "UNIQUE") {
				return domain.Errorf(domain.Conflict, "project %q exists already", name)
			}
			return err
		}
		p.ID, err = res.LastInsertId()
		return err
	})
	return p, err
}

// Projects lists the registered projects by name.
func (s *Store) Projects(ctx context.Context) ([]domain.Project, error) {
	return queryAll(ctx, s.db, scanProject, `SELECT `+projectColumns+` FROM projects WHERE removed_at IS NULL ORDER BY name`)
}

// Project finds a project by ID. It also finds a removed project, because the
// items of that project stay visible.
func (s *Store) Project(ctx context.Context, id int64) (domain.Project, error) {
	p, err := scanProject(s.db.QueryRowContext(ctx, `SELECT `+projectColumns+` FROM projects WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return p, domain.Errorf(domain.NotFound, "project %d does not exist", id)
	}
	return p, err
}

// RemoveProject removes a project that has no queued or active items.
func (s *Store) RemoveProject(ctx context.Context, id int64) error {
	return s.write(ctx, func(t *tx) error {
		var busy int
		if err := t.QueryRowContext(ctx, `SELECT count(*) FROM work_items WHERE project_id = ? AND state NOT IN ('done','failed','cancelled')`, id).Scan(&busy); err != nil {
			return err
		}
		if busy > 0 {
			return domain.Errorf(domain.Conflict, "the project has %d queued or active work items (cancel their tasks first)", busy)
		}
		res, err := t.ExecContext(ctx, `UPDATE projects SET removed_at = ? WHERE id = ? AND removed_at IS NULL`, stamp(t.now), id)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return errors.Join(err, domain.Errorf(domain.NotFound, "project %d does not exist", id))
		}
		return nil
	})
}

func scanProject(r scanner) (p domain.Project, err error) {
	err = r.Scan(&p.ID, &p.Name, &p.RepoPath, &p.BaseBranch, timeInto{&p.CreatedAt})
	return p, err
}

// --- work items ---

const runColumns = `r.id, r.work_item_id, r.attempt, r.round, r.model, r.state, r.rex_session_id, r.rex_window_id, r.rex_block_id, r.rex_label,
	r.worktree_path, r.branch, r.base_commit, r.base_tree, r.head_commit, r.needs_input_kind, r.needs_input_detail, r.result_json, r.commits, r.error,
	r.started_at, r.turn_started_at, r.last_activity_at, r.finished_at`

const itemQuery = `SELECT i.id, i.task_id, t.title, i.step_id, i.kind, i.position, i.model, i.gate, i.criteria, i.project_id, p.name, i.title, i.prompt, i.state, i.priority, i.permission_mode, i.source,
	i.created_at, i.updated_at, i.target_id, i.target_round, i.target_asked_at FROM work_items i JOIN tasks t ON t.id = i.task_id JOIN projects p ON p.id = i.project_id`

// Items lists the work items of the user, newest first. Empty filters match all
// items. The items of the conductor are not included, nor the splits that ended.
func (s *Store) Items(ctx context.Context, state domain.ItemState, project string) ([]domain.Item, error) {
	return s.items(ctx, `(? = '' OR i.state = ?) AND (? = '' OR p.name = ?) AND i.kind <> 'conductor' AND NOT (i.kind = 'expand' AND i.state = 'done')
		ORDER BY i.id DESC`, state, state, project, project)
}

// items reads the items that match a condition, with their latest run.
func (s *Store) items(ctx context.Context, where string, args ...any) ([]domain.Item, error) {
	items, err := queryAll(ctx, s.db, scanItem, itemQuery+` WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	ids := make([]int64, len(items))
	for i := range items {
		ids[i] = items[i].ID
	}
	list, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	runs, err := queryAll(ctx, s.db, scanRun, `SELECT `+runColumns+` FROM runs r
		WHERE r.work_item_id IN (SELECT value FROM json_each(?))
		AND r.attempt = (SELECT max(attempt) FROM runs WHERE work_item_id = r.work_item_id)`, string(list))
	if err != nil {
		return nil, err
	}
	latest := make(map[int64]*domain.Run, len(runs))
	for i := range runs {
		latest[runs[i].ItemID] = &runs[i]
	}
	for i := range items {
		items[i].Run = latest[items[i].ID]
	}
	return items, nil
}

// Item finds one work item with its latest run.
func (s *Store) Item(ctx context.Context, id int64) (domain.Item, error) {
	item, err := scanItem(s.db.QueryRowContext(ctx, itemQuery+` WHERE i.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return item, itemNotFound(id)
	}
	if err != nil {
		return item, err
	}
	runs, err := s.Runs(ctx, id)
	if len(runs) > 0 {
		item.Run = &runs[0]
	}
	return item, err
}

// Runs lists the runs of an item, latest first.
func (s *Store) Runs(ctx context.Context, itemID int64) ([]domain.Run, error) {
	return queryAll(ctx, s.db, scanRun, `SELECT `+runColumns+` FROM runs r WHERE r.work_item_id = ? ORDER BY r.attempt DESC`, itemID)
}

// Events lists the timeline of an item, oldest first.
func (s *Store) Events(ctx context.Context, itemID int64) ([]domain.Event, error) {
	return s.events(ctx, `work_item_id = ?`, itemID)
}

func (s *Store) events(ctx context.Context, where string, args ...any) ([]domain.Event, error) {
	return queryAll(ctx, s.db, func(r scanner) (e domain.Event, err error) {
		var payload string
		if err = r.Scan(&e.ID, &e.ItemID, &e.RunID, &e.Type, &payload, timeInto{&e.CreatedAt}); err == nil {
			err = json.Unmarshal([]byte(payload), &e.Payload)
		}
		return e, err
	}, `SELECT id, work_item_id, run_id, type, payload, created_at FROM events WHERE `+where+` ORDER BY id`, args...)
}

// CancelQueued cancels an item that has no active run.
func (s *Store) CancelQueued(ctx context.Context, id int64) error {
	return s.write(ctx, func(t *tx) error {
		var active bool
		if err := t.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM runs WHERE work_item_id = ? AND state IN `+liveStates+`)`, id).Scan(&active); err != nil {
			return err
		}
		if active {
			return domain.Errorf(domain.Conflict, "work item %d has an active run", id)
		}
		if err := t.moveItem(id, domain.ItemCancelled); err != nil {
			return err
		}
		return t.event(id, nil, "cancelled", nil)
	})
}

// --- runs ---

const (
	activeStates = `('starting','running','needs_input')`                                 // these occupy a slot
	liveStates   = `('starting','running','needs_input','awaiting_approval','in_review')` // not ended
)

// LiveRuns lists the runs that did not end, oldest first. The runs at a gate
// are included.
func (s *Store) LiveRuns(ctx context.Context) ([]domain.Run, error) {
	return queryAll(ctx, s.db, scanRun, `SELECT `+runColumns+` FROM runs r WHERE r.state IN `+liveStates+` ORDER BY r.id`)
}

// BusySlots counts the runs that occupy a slot. An agent that waits for an
// answer of the conductor lends its slot to the conductor.
func (s *Store) BusySlots(ctx context.Context) (n int, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT count(*) FROM runs r WHERE r.state IN `+activeStates+` AND NOT (r.state = 'needs_input'
		AND EXISTS (SELECT 1 FROM work_items c WHERE c.target_id = r.work_item_id AND c.state IN ('queued','running','needs_input')))`).Scan(&n)
	return n, err
}

// claimNext selects the queued item to start next: the conductor first, because
// an agent waits for it, then high priority, then the oldest task. The items of
// a task share a worktree, thus a task has only one live item at a time. The
// conductor changes no files and can work beside it.
const claimNext = `SELECT i.id, i.model FROM work_items i WHERE i.state = 'queued' AND (i.kind = 'conductor' OR NOT EXISTS (
		SELECT 1 FROM work_items o WHERE o.task_id = i.task_id AND o.kind <> 'conductor' AND o.state IN ('running','needs_input','awaiting_approval','in_review')))
	ORDER BY i.kind = 'conductor' DESC, i.priority DESC, i.task_id, i.position, i.id LIMIT 1`

// Claim starts a run for up to n queued items.
func (s *Store) Claim(ctx context.Context, n int) ([]domain.Run, error) {
	runs := []domain.Run{}
	err := s.write(ctx, func(t *tx) error {
		for range max(n, 0) {
			var item, id int64
			var model string
			err := t.QueryRowContext(ctx, claimNext).Scan(&item, &model)
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			if err := t.moveItem(item, domain.ItemRunning); err != nil {
				return err
			}
			res, err := t.ExecContext(ctx, `INSERT INTO runs (work_item_id, attempt, round, model, state, started_at, last_activity_at)
				SELECT ?, coalesce(max(attempt), 0) + 1, coalesce(max(round), 0) + 1, ?, 'starting', ?, ? FROM runs WHERE work_item_id = ?`,
				item, model, stamp(t.now), stamp(t.now), item)
			if err != nil {
				return err
			}
			if id, err = res.LastInsertId(); err != nil {
				return err
			}
			if _, err := t.ExecContext(ctx, `UPDATE runs SET rex_label = ? WHERE id = ?`, fmt.Sprintf("orc-run-%d", id), id); err != nil {
				return err
			}
			if err := t.event(item, &id, "claimed", nil); err != nil {
				return err
			}
			run, err := t.run(id)
			if err != nil {
				return err
			}
			runs = append(runs, run)
		}
		return nil
	})
	return runs, err
}

// PlaceRun records where a run works and the state of the worktree before it.
// The worktree also becomes the worktree of the task.
func (s *Store) PlaceRun(ctx context.Context, run domain.Run) error {
	return s.write(ctx, func(t *tx) error {
		_, err := t.ExecContext(ctx, `UPDATE runs SET worktree_path = ?, branch = ?, base_commit = ?, base_tree = ? WHERE id = ?`,
			run.Worktree, run.Branch, run.BaseCommit, run.BaseTree, run.ID)
		if err == nil {
			_, err = t.ExecContext(ctx, `UPDATE tasks SET worktree_path = ?, branch = ? WHERE id = (SELECT task_id FROM work_items WHERE id = ?)`,
				run.Worktree, run.Branch, run.ItemID)
		}
		return err
	})
}

// Move is a state change of a run.
type Move struct {
	To     domain.RunState
	At     time.Time // time of the activity that caused the move; zero means now
	Block  *domain.BlockRef
	Turn   bool // a turn of the agent started
	Input  domain.InputKind
	Detail string // what the agent waits for
	Result *domain.Result
	// Commits is the number of commits that a finished run made.
	Commits *int
	Error   string
	// Snapshot is what the agent produced until the end of the round.
	Snapshot *domain.Snapshot
	// NextRound starts a new round.
	NextRound bool
	// Decision is the decision of the conductor that caused the move.
	Decision *domain.Decision
}

// MoveRun changes the state of a run and of its item, and writes the event.
func (s *Store) MoveRun(ctx context.Context, id int64, m Move) error {
	return s.write(ctx, func(t *tx) error { return t.moveRun(id, m) })
}

func (t *tx) moveRun(id int64, m Move) error {
	run, err := t.run(id)
	if err != nil {
		return err
	}
	// A run that needs input can change only what it waits for.
	// A new round can also start while the last one waits for a decision.
	sameState := run.State == m.To && (m.To == domain.RunNeedsInput || m.To.AtGate() && m.NextRound)
	if !sameState {
		if err := domain.CheckRunMove(run.State, m.To); err != nil {
			return err
		}
	}
	if to := m.To.ItemState(); to != run.State.ItemState() {
		if err := t.moveItem(run.ItemID, to); err != nil {
			return err
		}
	}
	if m.At.IsZero() {
		m.At = t.now
	}
	if m.Decision != nil {
		if err := t.addDecision(run, *m.Decision); err != nil {
			return err
		}
	}
	if run.State == domain.RunAwaitingApproval && m.To != domain.RunAwaitingApproval {
		if err := t.closeQuestion(run.ItemID, domain.QuestionUnanswered, ""); err != nil {
			return err
		}
	}
	if m.Result == nil && run.State.AtGate() && m.To != domain.RunRunning {
		m.Result = run.Result // the decision does not change what the agent reported
	}
	run.State, run.LastActivityAt = m.To, m.At
	run.InputKind, run.InputDetail, run.Error = m.Input, m.Detail, m.Error
	payload := map[string]any{}
	if m.Block != nil {
		run.Block = m.Block
		payload["block_id"] = m.Block.BlockID
	}
	if m.Turn && run.TurnStartedAt == nil {
		run.TurnStartedAt = &m.At
	}
	if m.Commits != nil {
		run.Commits = m.Commits
	}
	if m.To.Ended() {
		run.FinishedAt = &t.now
	}
	if m.NextRound {
		run.Round++
	}
	if m.Snapshot != nil {
		run.HeadCommit = m.Snapshot.Commit
		if err := t.saveSnapshot(run, *m.Snapshot); err != nil {
			return err
		}
	}
	var result *string
	if m.Result != nil {
		text, err := json.Marshal(m.Result)
		if err != nil {
			return err
		}
		result = ptr(string(text))
		payload["summary"] = m.Result.Summary
	}
	if m.Error != "" {
		payload["error"] = m.Error
	}
	if m.Input != "" {
		payload["kind"] = m.Input
	}
	if m.Detail != "" {
		payload["detail"] = m.Detail
	}
	if m.To.AtGate() || m.NextRound {
		payload["round"] = run.Round
	}
	block := domain.BlockRef{}
	if run.Block != nil {
		block = *run.Block
	}
	if m.Block != nil {
		if _, err := t.ExecContext(t.ctx, `UPDATE tasks SET rex_window_id = ? WHERE id = (SELECT task_id FROM work_items WHERE id = ? AND kind = 'step')`,
			block.WindowID, run.ItemID); err != nil {
			return err
		}
	}
	if _, err := t.ExecContext(t.ctx, `UPDATE runs SET state = ?, round = ?, head_commit = ?, rex_session_id = nullif(?,''), rex_window_id = nullif(?,''), rex_block_id = nullif(?,''),
			needs_input_kind = ?, needs_input_detail = ?, result_json = ?, commits = ?, error = ?, turn_started_at = ?, last_activity_at = ?, finished_at = ? WHERE id = ?`,
		run.State, run.Round, run.HeadCommit, block.SessionID, block.WindowID, block.BlockID, run.InputKind, run.InputDetail, result, run.Commits, run.Error,
		stampPtr(run.TurnStartedAt), stamp(run.LastActivityAt), stampPtr(run.FinishedAt), id); err != nil {
		return err
	}
	return t.event(run.ItemID, &id, string(m.To), payload)
}

// TouchRun records activity that does not change the state.
func (s *Store) TouchRun(ctx context.Context, id int64, at time.Time, turn bool) error {
	_, err := s.db.ExecContext(ctx, `UPDATE runs SET last_activity_at = max(last_activity_at, ?),
		turn_started_at = CASE WHEN ? THEN coalesce(turn_started_at, ?) ELSE turn_started_at END WHERE id = ?`,
		stamp(at), turn, stamp(at), id)
	return err
}

// MarkStalled writes one "stalled" event for each period without activity.
func (s *Store) MarkStalled(ctx context.Context, run domain.Run) error {
	return s.write(ctx, func(t *tx) error {
		var marked bool
		if err := t.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM events WHERE run_id = ? AND type = 'stalled' AND created_at > ?)`,
			run.ID, stamp(run.LastActivityAt)).Scan(&marked); err != nil || marked {
			return err
		}
		return t.event(run.ItemID, &run.ID, "stalled", map[string]any{"last_activity_at": run.LastActivityAt})
	})
}

// AddRunEvent appends an event that does not change the state.
func (s *Store) AddRunEvent(ctx context.Context, run domain.Run, typ string, payload map[string]any) error {
	return s.write(ctx, func(t *tx) error { return t.event(run.ItemID, &run.ID, typ, payload) })
}

func (t *tx) run(id int64) (domain.Run, error) {
	return scanRun(t.QueryRowContext(t.ctx, `SELECT `+runColumns+` FROM runs r WHERE r.id = ?`, id))
}

// --- scan helpers ---

type scanner interface{ Scan(...any) error }

type querier interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// queryAll reads all the rows before it returns, thus the connection is free again.
func queryAll[T any](ctx context.Context, q querier, scan func(scanner) (T, error), query string, args ...any) ([]T, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []T{}
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func scanItem(r scanner) (i domain.Item, err error) {
	var target sql.NullInt64
	var round int
	var asked string
	err = r.Scan(&i.ID, &i.TaskID, &i.TaskTitle, &i.StepID, &i.Kind, &i.Position, &i.Model, &i.Gate, &i.Criteria, &i.ProjectID, &i.Project, &i.Title, &i.Prompt, &i.State, &i.Priority, &i.PermissionMode, &i.Source,
		timeInto{&i.CreatedAt}, timeInto{&i.UpdatedAt}, &target, &round, &asked)
	if err == nil && target.Valid {
		i.Target = &domain.Target{ItemID: target.Int64, Round: round}
		if asked != "" {
			i.Target.AskedAt, err = time.Parse(timeFormat, asked)
		}
	}
	return i, err
}

func scanRun(r scanner) (run domain.Run, err error) {
	var session, window, block, result, turn, finished sql.NullString
	err = r.Scan(&run.ID, &run.ItemID, &run.Attempt, &run.Round, &run.Model, &run.State, &session, &window, &block, &run.Label,
		&run.Worktree, &run.Branch, &run.BaseCommit, &run.BaseTree, &run.HeadCommit, &run.InputKind, &run.InputDetail, &result, &run.Commits, &run.Error,
		timeInto{&run.StartedAt}, &turn, timeInto{&run.LastActivityAt}, &finished)
	if err != nil {
		return run, err
	}
	if block.Valid {
		run.Block = &domain.BlockRef{SessionID: session.String, WindowID: window.String, BlockID: block.String}
	}
	if result.Valid {
		if err := json.Unmarshal([]byte(result.String), &run.Result); err != nil {
			return run, err
		}
	}
	if run.TurnStartedAt, err = parsePtr(turn); err != nil {
		return run, err
	}
	run.FinishedAt, err = parsePtr(finished)
	return run, err
}

// timeInto scans a text timestamp into a time.Time.
type timeInto struct{ t *time.Time }

func (d timeInto) Scan(v any) (err error) {
	switch v := v.(type) {
	case string:
		*d.t, err = time.Parse(timeFormat, v)
	case time.Time:
		*d.t = v.UTC()
	default:
		err = fmt.Errorf("unexpected timestamp type %T", v)
	}
	return err
}

func parsePtr(s sql.NullString) (*time.Time, error) {
	if !s.Valid {
		return nil, nil
	}
	t, err := time.Parse(timeFormat, s.String)
	return &t, err
}

func stamp(t time.Time) string { return t.UTC().Format(timeFormat) }

func stampPtr(t *time.Time) *string {
	if t == nil {
		return nil
	}
	return ptr(stamp(*t))
}

func ptr[T any](v T) *T { return &v }

func itemNotFound(id int64) error {
	return domain.Errorf(domain.NotFound, "work item %d does not exist", id)
}
