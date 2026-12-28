CREATE TABLE projects (
  id          INTEGER PRIMARY KEY,
  name        TEXT NOT NULL,
  repo_path   TEXT NOT NULL,
  base_branch TEXT NOT NULL,
  created_at  TEXT NOT NULL,
  removed_at  TEXT            -- set when the project is removed; its items keep their history
);
CREATE UNIQUE INDEX projects_name ON projects (name) WHERE removed_at IS NULL;

CREATE TABLE work_items (
  id              INTEGER PRIMARY KEY,
  project_id      INTEGER NOT NULL REFERENCES projects(id),
  title           TEXT NOT NULL,
  prompt          TEXT NOT NULL,
  state           TEXT NOT NULL CHECK (state IN
                    ('queued','running','needs_input','done','failed','cancelled')),
  priority        INTEGER NOT NULL DEFAULT 0,
  permission_mode TEXT NOT NULL,
  source          TEXT NOT NULL CHECK (source IN ('ui','cli')),
  created_at      TEXT NOT NULL,
  updated_at      TEXT NOT NULL
);
CREATE INDEX work_items_claim ON work_items (state, priority DESC, created_at);

CREATE TABLE runs (
  id                 INTEGER PRIMARY KEY,
  work_item_id       INTEGER NOT NULL REFERENCES work_items(id),
  attempt            INTEGER NOT NULL,
  state              TEXT NOT NULL CHECK (state IN
                       ('starting','running','needs_input',
                        'succeeded','failed','cancelled','lost')),
  rex_session_id     TEXT,
  rex_window_id      TEXT,
  rex_block_id       TEXT,
  rex_label          TEXT NOT NULL DEFAULT '',
  worktree_path      TEXT NOT NULL DEFAULT '',
  branch             TEXT NOT NULL DEFAULT '',
  needs_input_kind   TEXT NOT NULL DEFAULT '',   -- 'message' | 'question' | 'permission' | ''
  needs_input_detail TEXT NOT NULL DEFAULT '',
  result_json        TEXT,
  commits            INTEGER,
  error              TEXT NOT NULL DEFAULT '',
  started_at         TEXT NOT NULL,
  turn_started_at    TEXT,                       -- when the first turn started
  last_activity_at   TEXT NOT NULL,
  finished_at        TEXT,
  UNIQUE (work_item_id, attempt)
);
-- At most one active run per work item.
CREATE UNIQUE INDEX runs_one_active ON runs (work_item_id)
  WHERE state IN ('starting','running','needs_input');

CREATE TABLE events (
  id           INTEGER PRIMARY KEY,
  work_item_id INTEGER NOT NULL REFERENCES work_items(id),
  run_id       INTEGER REFERENCES runs(id),
  type         TEXT NOT NULL,
  payload      TEXT NOT NULL DEFAULT '{}',
  created_at   TEXT NOT NULL
);
CREATE INDEX events_by_item ON events (work_item_id, id);
