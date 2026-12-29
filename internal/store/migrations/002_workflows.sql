-- Foreign keys are off during the migrations, and are checked at the end.
CREATE TABLE tasks (
  id              INTEGER PRIMARY KEY,
  project_id      INTEGER NOT NULL REFERENCES projects(id),
  title           TEXT NOT NULL,
  workflow_json   TEXT NOT NULL,               -- snapshot of the workflow
  input_json      TEXT NOT NULL DEFAULT '{}',
  -- The approved entries of the for_each steps: {"<step>": {...}}.
  expansions_json TEXT NOT NULL DEFAULT '{}',
  state           TEXT NOT NULL CHECK (state IN
                    ('running','needs_input','done','failed','cancelled')),
  worktree_path   TEXT NOT NULL DEFAULT '',
  branch          TEXT NOT NULL DEFAULT '',
  rex_window_id   TEXT NOT NULL DEFAULT '',
  source          TEXT NOT NULL CHECK (source IN ('ui','cli')),
  created_at      TEXT NOT NULL,
  updated_at      TEXT NOT NULL
);

-- Each work item of the first version becomes a task with the same ID.
INSERT INTO tasks (id, project_id, title, workflow_json, input_json, state, worktree_path, branch, source, created_at, updated_at)
SELECT i.id, i.project_id, i.title,
  json_object('name', 'single',
    'inputs', json_array(json_object('name', 'prompt', 'type', 'text', 'label', 'Prompt')),
    'conductor', json_object('model', '', 'max_revisions', 0, 'answers_questions', json('false')),
    'steps', json_array(json_object('id', 'main', 'title', '{{task.title}}', 'prompt', '{{input.prompt}}',
      'needs', json_array(), 'model', '', 'permission_mode', i.permission_mode, 'outputs', json_array(),
      'gate', 'none', 'criteria', ''))),
  json_object('prompt', i.prompt),
  CASE i.state WHEN 'queued' THEN 'running' ELSE i.state END,
  coalesce(r.worktree_path, ''), coalesce(r.branch, ''), i.source, i.created_at, i.updated_at
FROM work_items i LEFT JOIN runs r ON r.work_item_id = i.id
  AND r.attempt = (SELECT max(attempt) FROM runs WHERE work_item_id = i.id);

CREATE TABLE work_items_new (
  id              INTEGER PRIMARY KEY,
  task_id         INTEGER NOT NULL REFERENCES tasks(id),
  step_id         TEXT NOT NULL,
  kind            TEXT NOT NULL CHECK (kind IN ('step','expand','conductor')),
  position        INTEGER NOT NULL,            -- order of the step in the task
  project_id      INTEGER NOT NULL REFERENCES projects(id),
  title           TEXT NOT NULL,
  prompt          TEXT NOT NULL,
  model           TEXT NOT NULL DEFAULT '',
  gate            TEXT NOT NULL DEFAULT 'none',
  criteria        TEXT NOT NULL DEFAULT '',
  state           TEXT NOT NULL CHECK (state IN
                    ('blocked','queued','running','needs_input','awaiting_approval','in_review',
                     'done','failed','cancelled')),
  priority        INTEGER NOT NULL DEFAULT 0,
  permission_mode TEXT NOT NULL,
  source          TEXT NOT NULL CHECK (source IN ('ui','cli')),
  -- Only for the kind 'conductor': the item and the round to decide about, and
  -- the last activity of a subagent that asks a question ('' for a review).
  target_id       INTEGER REFERENCES work_items(id),
  target_round    INTEGER NOT NULL DEFAULT 0,
  target_asked_at TEXT NOT NULL DEFAULT '',
  created_at      TEXT NOT NULL,
  updated_at      TEXT NOT NULL
);
INSERT INTO work_items_new (id, task_id, step_id, kind, position, project_id, title, prompt, state, priority, permission_mode, source, created_at, updated_at)
SELECT id, id, 'main', 'step', 0, project_id, title, prompt, state, priority, permission_mode, source, created_at, updated_at FROM work_items;
DROP TABLE work_items;
ALTER TABLE work_items_new RENAME TO work_items;
CREATE INDEX work_items_claim ON work_items (state, priority DESC, task_id, position);
CREATE INDEX work_items_by_task ON work_items (task_id, position, id);

CREATE TABLE work_item_needs (
  work_item_id INTEGER NOT NULL REFERENCES work_items(id),
  needs_step   TEXT NOT NULL,
  PRIMARY KEY (work_item_id, needs_step)
);

CREATE TABLE runs_new (
  id                 INTEGER PRIMARY KEY,
  work_item_id       INTEGER NOT NULL REFERENCES work_items(id),
  attempt            INTEGER NOT NULL,
  round              INTEGER NOT NULL DEFAULT 1,
  model              TEXT NOT NULL DEFAULT '',
  state              TEXT NOT NULL CHECK (state IN
                       ('starting','running','needs_input','awaiting_approval','in_review',
                        'succeeded','failed','cancelled','lost')),
  rex_session_id     TEXT,
  rex_window_id      TEXT,
  rex_block_id       TEXT,
  rex_label          TEXT NOT NULL DEFAULT '',
  worktree_path      TEXT NOT NULL DEFAULT '',
  branch             TEXT NOT NULL DEFAULT '',
  base_commit        TEXT NOT NULL DEFAULT '',   -- the worktree when the step started
  base_tree          TEXT NOT NULL DEFAULT '',   -- the same, with the files that were not committed
  head_commit        TEXT NOT NULL DEFAULT '',   -- the worktree at the end of the last round
  needs_input_kind   TEXT NOT NULL DEFAULT '',   -- 'message' | 'question' | 'permission' | ''
  needs_input_detail TEXT NOT NULL DEFAULT '',
  result_json        TEXT,
  commits            INTEGER,
  error              TEXT NOT NULL DEFAULT '',
  started_at         TEXT NOT NULL,
  turn_started_at    TEXT,
  last_activity_at   TEXT NOT NULL,
  finished_at        TEXT,
  UNIQUE (work_item_id, attempt)
);
INSERT INTO runs_new (id, work_item_id, attempt, state, rex_session_id, rex_window_id, rex_block_id, rex_label, worktree_path, branch,
  needs_input_kind, needs_input_detail, result_json, commits, error, started_at, turn_started_at, last_activity_at, finished_at)
SELECT id, work_item_id, attempt, state, rex_session_id, rex_window_id, rex_block_id, rex_label, worktree_path, branch,
  needs_input_kind, needs_input_detail, result_json, commits, error, started_at, turn_started_at, last_activity_at, finished_at FROM runs;
DROP TABLE runs;
ALTER TABLE runs_new RENAME TO runs;
CREATE UNIQUE INDEX runs_one_active ON runs (work_item_id)
  WHERE state IN ('starting','running','needs_input','awaiting_approval','in_review');

CREATE TABLE artifacts (
  id           INTEGER PRIMARY KEY,
  work_item_id INTEGER NOT NULL REFERENCES work_items(id),
  round        INTEGER NOT NULL,
  path         TEXT NOT NULL,
  sha256       TEXT NOT NULL,
  size         INTEGER NOT NULL,
  content      TEXT,                     -- NULL when binary or too large
  UNIQUE (work_item_id, round, path)
);

-- The code change of a round. It is stored, because a cleanup removes the worktree.
CREATE TABLE changes (
  work_item_id INTEGER NOT NULL REFERENCES work_items(id),
  round        INTEGER NOT NULL,
  path         TEXT NOT NULL,
  status       TEXT NOT NULL,            -- 'added' | 'modified' | 'deleted'
  patch        TEXT,                     -- NULL when binary or too large
  PRIMARY KEY (work_item_id, round, path)
);

CREATE TABLE comments (
  id           INTEGER PRIMARY KEY,
  work_item_id INTEGER NOT NULL REFERENCES work_items(id),
  round        INTEGER NOT NULL,
  path         TEXT NOT NULL DEFAULT '', -- '' for a general comment
  line_start   INTEGER NOT NULL DEFAULT 0,
  line_end     INTEGER NOT NULL DEFAULT 0,
  quote        TEXT NOT NULL DEFAULT '', -- the text of the lines
  body         TEXT NOT NULL,
  author       TEXT NOT NULL CHECK (author IN ('user','conductor')),
  state        TEXT NOT NULL CHECK (state IN ('draft','sent','resolved')),
  created_at   TEXT NOT NULL
);
CREATE INDEX comments_by_item ON comments (work_item_id, id);

CREATE TABLE questions (
  id           INTEGER PRIMARY KEY,
  work_item_id INTEGER NOT NULL REFERENCES work_items(id),
  body         TEXT NOT NULL,
  answer       TEXT NOT NULL DEFAULT '',
  detail       TEXT NOT NULL DEFAULT '', -- a dialog that the agent shows before it answers
  state        TEXT NOT NULL CHECK (state IN ('open','answered','unanswered')),
  created_at   TEXT NOT NULL,
  answered_at  TEXT
);
CREATE UNIQUE INDEX questions_one_open ON questions (work_item_id) WHERE state = 'open';

CREATE TABLE decisions (
  id           INTEGER PRIMARY KEY,
  task_id      INTEGER NOT NULL REFERENCES tasks(id),
  work_item_id INTEGER NOT NULL REFERENCES work_items(id),
  round        INTEGER NOT NULL,
  decision     TEXT NOT NULL,
  reason       TEXT NOT NULL DEFAULT '',
  body_json    TEXT NOT NULL,
  created_at   TEXT NOT NULL
);
