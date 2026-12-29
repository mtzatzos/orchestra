# Orchestra: workflows specification

| | |
|---|---|
| Status | v0.2: stages W0 to W4 are implemented; W5 is not. Section 18 lists the decisions and the differences from this design |
| Date | 2026-12-28 |
| Builds on | [SPEC.md](SPEC.md) v0.2 (the implemented MVP) and [docs/spike.md](docs/spike.md) |
| Whiteboard | https://claude.ai/artifact/7mCdMtyWWxUxqQfPXzKpxP |

## 1. Summary

The MVP runs one agent per work item. This specification adds **workflows**: a user-written file that turns one task into a pipeline of work items, each run by its own agent, with gates between steps where a human or a conductor agent decides whether to go on.

The additions are:

1. **Workflows and tasks.** A task is one run of a workflow. It splits into work items, either as listed in the workflow or generated from a file that an earlier step wrote.
2. **Gates.** A step can stop for approval. At a human gate the user previews the step's artifacts, comments on specific lines, asks the agent questions, and then approves or requests changes.
3. **A conductor.** An LLM agent that reviews steps, guides the subagents and escalates to the user. The reconcile loop stays plain code.
4. **A model per step.** The workflow names the model each step runs on.
5. **A tab per task.** In Rex, each task gets its own tab and each step runs in a pane of that tab.

OpenSpec is the worked example throughout, but nothing in the design is specific to it.

## 2. Requirements and their source

Stated by the user (2026-12-28):

| # | Requirement |
|---|---|
| R1 | Support workflows such as OpenSpec. The user can define their own workflow |
| R2 | A task is split into multiple work items, and the user can define those items |
| R3 | An orchestrator guides subagents through the items, or asks the user for input |
| R4 | The UI previews the artifacts that are about to be approved |
| R5 | The UI lets the user comment on specific lines of a file |
| R6 | The UI lets the user ask the agent about something |
| R7 | The workflow defines which model is used for each step |
| R8 | When a task starts, Orchestra opens a new Rex tab and runs each step in a pane |

Everything else in this document is a proposed design that meets those requirements. Section 16 lists the choices that are still open.

## 3. Non-goals

- A general-purpose workflow engine. There are no loops, no conditions and no expressions beyond template variables.
- Workers other than Claude Code. The model field is passed through so that other workers can use it later.
- Pushing branches or opening pull requests at the end of a task.
- Sharing workflows between machines. A workflow is a file; it travels with the repository if it is stored there.

## 4. Concepts

- **Workflow**: a YAML file that defines steps, their order, their gates and their models.
- **Task**: one run of a workflow for one request, in one project. It owns a git worktree, a branch and a Rex tab.
- **Step**: one entry in a workflow.
- **Work item**: one instance of a step, run by one agent. This is the MVP's work item with a task and a step attached. A step with `for_each` produces several work items.
- **Gate**: a stop after a step. A `human` gate waits for the user. A `conductor` gate waits for the conductor.
- **Artifact**: a file that a step declares as an output and that the step created or changed.
- **Round**: one finished attempt at a step. Requesting changes starts the next round with the same agent.
- **Conductor**: an agent that makes judgement calls about a task. It holds no state; the database does.

A work item made with `orc add` becomes a task with the built-in one-step workflow `single`, so there is one model and not two (open question Q1).

## 5. Workflow definition

### 5.1 Location

Orchestra looks in two places. A project file with the same name wins.

1. `<repo>/.orchestra/workflows/<name>.yaml`
2. `~/.orchestra/workflows/<name>.yaml`

The project location is a change to the MVP: `/.orchestra/` is in the repository's git exclude file today. The exclude pattern becomes narrower, so that `.orchestra/workflows/` can be committed (section 13.4).

### 5.2 Example: OpenSpec

```yaml
name: openspec
description: Spec-driven change with OpenSpec
input:
  idea: { type: text, label: "What do you want to build?" }

defaults:
  model: sonnet
  permission_mode: manual

conductor:
  model: opus
  max_revisions: 2

steps:
  - id: propose
    title: Propose the change
    model: opus
    prompt: |
      Use the OpenSpec propose workflow for this idea: {{input.idea}}
      Stop when the proposal, the spec deltas and tasks.md are written.
    outputs:
      - openspec/changes/*/proposal.md
      - openspec/changes/*/design.md
      - openspec/changes/*/specs/**/*.md
      - openspec/changes/*/tasks.md
    gate: human

  - id: implement
    title: "Implement: {{item.title}}"
    needs: [propose]
    for_each:
      from: openspec/changes/*/tasks.md
      split: markdown_sections
      level: 2
    prompt: |
      Use the OpenSpec apply workflow, for this task group only:
      {{item.title}}

      {{item.body}}
    gate: conductor
    criteria: |
      Every checkbox of the task group is ticked in tasks.md.
      The tests pass.

  - id: archive
    title: Archive the change
    needs: [implement]
    model: haiku
    prompt: Use the OpenSpec archive workflow for this change.
```

This workflow requires `openspec init` in the project, which installs the OpenSpec commands for Claude Code. Model names here are examples.

### 5.3 Fields

Top level:

| Field | Required | Meaning |
|---|---|---|
| `name` | yes | Identifier, also the file name |
| `description` | no | Shown in the workflow picker |
| `input` | no | Named inputs the user fills in when creating a task. Types: `text`, `string` |
| `defaults.model` | no | Model for steps that name none |
| `defaults.permission_mode` | no | Permission mode for steps that name none |
| `conductor.model` | no | Model for the conductor |
| `conductor.max_revisions` | no | Rounds the conductor may request before it must ask the user. Default 2 |
| `steps` | yes | At least one step |

Step:

| Field | Required | Meaning |
|---|---|---|
| `id` | yes | Unique in the workflow. Letters, digits, `-`, `_` |
| `title` | no | Shown on cards. Can use template variables. Default: the `id` |
| `prompt` | yes | The task for the agent. Written to `.orchestra/prompt.md` with the standard footer, as in the MVP |
| `needs` | no | Step IDs that must be complete first. Default: the previous step |
| `model` | no | Model for this step |
| `permission_mode` | no | Permission mode for this step |
| `outputs` | no | Glob patterns, relative to the worktree, of the files this step produces. Required when `gate: human` |
| `gate` | no | `none` (default), `human` or `conductor` |
| `criteria` | no | What "good enough" means. Given to the conductor. Shown to the user at a human gate |
| `for_each` | no | Makes one work item per entry of a list (section 5.5) |

### 5.4 Template variables

`{{input.<name>}}`, `{{task.id}}`, `{{task.title}}`, `{{task.slug}}`, and inside a `for_each` step `{{item.index}}`, `{{item.title}}` and `{{item.body}}`. An unknown variable is a validation error. There are no expressions.

### 5.5 Dynamic splitting

`for_each` reads a file that an earlier step wrote and makes one work item per entry.

| Field | Meaning |
|---|---|
| `from` | Glob of the source file. It must match exactly one file when the step starts |
| `split` | `markdown_sections` (one item per heading of `level`), `checklist` (one item per top-level `- [ ]` entry), `lines`, or `json` (an array of `{title, body}`) |
| `level` | Heading level for `markdown_sections`. Default 2 |
| `parallel` | How many of the items may run at the same time. Default 1 (section 8.3) |

When the step before a `for_each` step has a human gate, the approval screen shows the entries that the split would produce, and the user can rename, remove, reorder and add entries before approving (R2). Orchestra stores the approved list on the task and does not read the file again.

### 5.6 Validation

`orc workflow validate <file>` and the server at task creation check that: step IDs are unique; `needs` refers to existing steps and has no cycle; a `human` gate has `outputs`; `for_each.from` can only be produced by an earlier step's `outputs` or already exist in the repository; all template variables are known; models and permission modes are not empty strings.

### 5.7 Workflow snapshot

A task stores a copy of the workflow as it was when the task was created. Editing the file changes new tasks only.

## 6. Tasks and states

### 6.1 Task states

| State | Meaning |
|---|---|
| `running` | At least one work item can still make progress |
| `needs_input` | Nothing is running and at least one item waits for the user (a question, a permission, or a human gate) |
| `done` | Every step is complete |
| `failed` | An item failed and nothing else can make progress |
| `cancelled` | The user cancelled the task |

The task state is derived from its work items in the same transaction as any item transition. It is stored so that lists can filter on it.

### 6.2 New work item states

The MVP states stay. Three are added:

| State | Meaning |
|---|---|
| `blocked` | Created, but a step it needs is not complete |
| `awaiting_approval` | The agent finished a round; a human gate waits for the user |
| `in_review` | The agent finished a round; a conductor gate waits for the conductor |

### 6.3 New transitions

| From | To | Trigger |
|---|---|---|
| (new) | `blocked` | Task created, or `for_each` expanded, and the step's needs are not complete |
| `blocked` | `queued` | The last needed step became complete |
| `running` / `needs_input` | `awaiting_approval` | Result file with `status: "success"` and the step has `gate: human` |
| `running` / `needs_input` | `in_review` | Result file with `status: "success"` and the step has `gate: conductor` |
| `awaiting_approval` / `in_review` | `done` | Approved |
| `awaiting_approval` / `in_review` | `running` | Changes requested: the review is delivered to the same agent, which starts the next round |
| `in_review` | `awaiting_approval` | The conductor escalates, or reaches `max_revisions` |
| `blocked` | `cancelled` | Task cancelled |

A step is **complete** when all its work items are `done`. A step with no gate goes straight to `done`, as in the MVP.

A failed item does not cancel the others. Items that are already running finish; items that need the failed step stay `blocked`. Retrying the failed item resumes the task.

### 6.4 Rounds use the same run

Requesting changes does not create a new run. The agent is still alive in its Rex block, at its prompt, with its context. Orchestra removes the old `.orchestra/result.json`, delivers the review (section 10.4), and the agent's next result file ends the next round. `runs.round` counts them.

This depends on the MVP keeping blocks open after a turn ends, which it does.

## 7. The reconcile loop

The loop stays the only writer of state and stays deterministic. It gains four duties:

1. **Unblock.** When an item becomes `done`, move every `blocked` item whose needs are now complete to `queued`.
2. **Expand.** When a `for_each` step becomes ready, create its work items from the approved list, or from the source file if there was no human gate before it.
3. **Hold at gates.** A finished round with a gate does not finish the item. The loop snapshots the artifacts (section 10.2) and moves the item to `awaiting_approval` or `in_review`.
4. **Call the conductor.** For an item in `in_review`, and for a subagent question when the workflow allows it, start a conductor decision (section 11) and apply its result.

The claim step is unchanged except that it never picks a `blocked` item. `max_concurrency` still limits the number of active runs across all tasks. Conductor decisions count against it.

## 8. Git: one worktree per task

### 8.1 Worktree and branch

- Path: `~/.orchestra/worktrees/<project>/task-<task id>`
- Branch: `orc/task-<task id>-<slug of title>`
- Created when the task's first item is dispatched. All steps of the task work in it, so each step sees the files and commits of the steps before it.

This replaces the MVP's worktree per work item. A one-step task behaves as before.

### 8.2 What each step contributed

When an item is dispatched, Orchestra records the branch head as `base_commit`. When a round finishes, it records the head as `head_commit`. The diff between them is the step's code change (section 10.1).

### 8.3 Parallel items

Agents that share a worktree would overwrite each other. Therefore:

- `for_each.parallel` defaults to 1: the items of a step run one after another.
- Steps that do not depend on each other also run one after another within a task, in workflow order.
- Running items of one task at the same time needs a worktree per item and a merge back into the task branch. That is stage W5 and is not designed here.

Different tasks still run in parallel, as work items do today.

## 9. Rex: a tab per task, a pane per step (R8)

### 9.1 Behaviour

- When the first item of a task is dispatched, Orchestra opens a new Rex tab (window) for the task and stores its window ID on the task.
- Every later item of the task starts as a split inside that tab.
- A pane that needs the user is marked by Rex's own program status, as today.
- When the task is `done` or `cancelled`, the tab stays until the user closes it or runs a cleanup command, consistent with the MVP's Q3.

### 9.2 Adapter change

`runtime.StartSpec` gains a placement:

```go
type StartSpec struct {
    Label     string
    Cwd       string
    Argv      []string
    Placement Placement
}

// Placement says where the block goes.
type Placement struct {
    // Title names a new tab. Used when Beside is nil.
    Title string
    // Beside splits an existing block instead of opening a tab.
    Beside *domain.BlockRef
    // Direction is "right", "left", "above" or "below".
    Direction string
}
```

With `Beside` nil the adapter uses `rex run`, which opens a new window and returns `.window_id`. Otherwise it uses `rex split`, which returns the new block ID in `.block_ids[0]`.

### 9.3 Layout

- The first pane fills the tab.
- Each next pane splits the most recent live pane of the task to the right. If that pane is gone, Orchestra splits any live pane of the task, and if there is none it opens a new tab and updates the task's window ID.

### 9.4 Pane lifetime

A pane must stay while its item is `running`, `needs_input`, `awaiting_approval` or `in_review`, because requesting changes and asking the agent both need the live agent. What happens after the item is `done` is open question Q2.

### 9.5 To verify with Rex 1.0.1

The MVP spike did not cover these:

1. How `rex split` names the block to split, and whether it accepts `-s`, `-c`, `--label`, `--focus=false` and `--keep-open` like `rex run`.
2. How to set the title of a tab.
3. What the layout looks like after a pane closes, and whether Orchestra must re-tile.
4. Whether `.window_id` is stable when panes are added and removed.

## 10. Human gates

### 10.1 Artifacts (R4)

An artifact of a round is a file that matches one of the step's `outputs` patterns **and** that the step created or changed, compared with `base_commit`. The second condition keeps files of older changes, which also match the pattern, off the screen.

Next to the artifacts the screen shows the **code change** of the round: the diff from `base_commit` to `head_commit`, file by file.

### 10.2 Snapshots

When a round finishes, the loop stores each artifact in the database: path, round, content hash and content. Text files only, 1 MB per file; larger and binary files are listed with their size and are not previewed.

Consequences:

- The user approves exactly what the agent produced in that round, even if the worktree changes later.
- The difference between two rounds is a comparison of two snapshots.
- A line comment refers to a line of a snapshot, which never changes.

### 10.3 The approval screen

Three columns, as sketched on the whiteboard:

| Column | Content |
|---|---|
| Artifacts | The files of the round with their open comment counts, then the code change |
| Preview | The selected file in one of three views: **Rendered** (Markdown as a page), **Diff** (against the previous round, or against `base_commit` in round 1), **Raw** |
| Decision | Ask the agent (section 10.5), the review summary, the list of work items the next step will create (editable, section 5.5), **Request changes** and **Approve** |

The step's `criteria` are shown above the decision.

- **Approve** moves the item to `done`. Open comments stay in the history.
- **Request changes** needs at least one comment, on a line or general.

### 10.4 Line comments and reviews (R5)

- A comment belongs to an item, a round, a file and a line range. A general comment has no file.
- Comments are drafts until the user presses **Request changes**. Then they are delivered together, as one review.
- Delivery: Orchestra writes `.orchestra/review-<round>.md` into the worktree, removes the old result file, and types one short message to the agent: "Read .orchestra/review-<round>.md, address every comment, then write the result file again." The review file lists each comment with its file, its line range and the quoted lines.
- In the next round each earlier comment is shown as **addressed** (its lines changed), **unchanged** (its lines are the same), or **outdated** (the file is gone). The user can resolve a comment by hand.

Delivering a review is safe because the item is `awaiting_approval`, which means the turn ended and no dialog is open (spike, answer 4).

### 10.5 Ask the agent (R6)

A question goes to the agent that did the step and does not change the item's state.

- Allowed only while the item is `awaiting_approval`. One question at a time per item.
- Delivery: Orchestra types "Answer this question in your last message, completely. Do not change any file." followed by the question.
- The answer is the last message of the turn. Orchestra starts Claude Code with a `Stop` hook (`--settings`), which saves that message in `.orchestra/replies/<run label>.json`. The settings of the user do not change. Rex has no function that gives the reply.
- An agent without such a file was started by an earlier version. It gets the instruction to write `.orchestra/answers/<question id>.md`.
- While a question is open, the loop does not treat the agent's turn signals as work on the step. When the turn ends it reads the answer and stores it. The signal can be faster than the hook, thus the loop waits 3 seconds for the answer.
- If the artifacts differ from the snapshot after the answer, Orchestra takes a new snapshot as the next round and tells the user that the agent changed files while answering.
- If there is no answer, the question is marked unanswered and the terminal capture is offered instead.

The worker's allowed tools must cover `.orchestra/answers/` so that an agent of an earlier version can answer without a permission prompt (section 13.3).

### 10.6 Open questions of the agent

The prompt of a step with a human gate tells the agent that it can add `questions` to `.orchestra/result.json`: `[{"question": "...", "options": ["<recommended>", "..."]}]`. They do not stop the agent.

- The approval screen shows them. The user selects an option or types an answer. `PUT /api/items/{id}/answer` (`question`, `answer`) saves it as a draft comment with the question as its quote. A new answer replaces the earlier one, and an empty answer removes it.
- `Request changes` sends the answers with the other comments. The agent then writes the result file again, with only the questions that are still open.

## 11. The conductor (R3)

### 11.1 Division of labour

| Job | Done by |
|---|---|
| Sequencing: what is ready, blocked or waiting | The reconcile loop, in code |
| Judgement: is a step good enough, what to tell the subagent, when to involve the user | The conductor, an LLM agent |

### 11.2 When it runs

1. An item enters `in_review` (a `conductor` gate).
2. A subagent of a task asks a question (`needs_input` with kind `message` or `question`), if the workflow sets `conductor.answers_questions: true`. Permission prompts always go to the user.

### 11.3 How it runs

Each decision is a separate, short-lived agent with no memory of earlier decisions. Its input is a file, `.orchestra/conductor/<decision id>.md`, that Orchestra writes:

- the task's input and the workflow's steps,
- the step's prompt and `criteria`,
- the paths of the round's artifacts and the code change,
- the task journal (section 11.5),
- for a question: the subagent's question.

It answers by writing `.orchestra/conductor/<decision id>.json`:

```json
{ "decision": "approve" | "revise" | "reply" | "ask_user",
  "feedback": "<for revise: what to change>",
  "answer":   "<for reply: the answer to the subagent>",
  "question": "<for ask_user: what the user must decide>",
  "reason":   "<one or two sentences, shown in the timeline>" }
```

The conductor runs through the existing `Worker` and `Runtime`, like any agent, with the conductor's model and a permission mode that cannot change files outside `.orchestra/conductor/`. This reuses the signal handling, the recovery and the result-file pattern of the MVP. Where its block is shown is open question Q3.

### 11.4 Applying a decision

| Decision | Effect |
|---|---|
| `approve` | Item to `done` |
| `revise` | The feedback is delivered as a review (section 10.4); item to `running`; the round counter goes up |
| `reply` | The answer is typed to the subagent. Only valid for a question |
| `ask_user` | For a gate: item to `awaiting_approval`, with the conductor's question shown. For a subagent question: the item stays `needs_input` for the user |

Limits, enforced by the loop and not by the conductor:

- After `conductor.max_revisions` rounds, the next `revise` becomes `ask_user`.
- A decision file that is missing, invalid or names an invalid decision becomes `ask_user`.
- The conductor never approves a `human` gate.

### 11.5 Journal

Orchestra appends one line per event to `.orchestra/journal.md` in the task worktree: step started, round finished, decision and reason, user approval, review delivered. It is the conductor's only memory and is also readable by the user.

## 12. Models (R7)

- Precedence: step `model`, then workflow `defaults.model`, then `default_model` in the config file, then none.
- The value is passed to the worker untouched. For Claude Code it becomes a `--model` option on the launch command. With no value, no option is passed and Claude Code uses its own default.
- The model is stored on the work item and on each run, shown on cards and in the task view.
- **Retry** can name a different model: `orc retry <id> --model <name>`.
- Orchestra does not validate model names. A name the worker rejects surfaces as a failed dispatch with the worker's error.

To verify with Claude Code 2.1.358: the exact option, and what the agent does on an unknown model name (exit, or a dialog).

## 13. Changes to existing parts

### 13.1 Data model (migration 002)

```sql
CREATE TABLE tasks (
  id             INTEGER PRIMARY KEY,
  project_id     INTEGER NOT NULL REFERENCES projects(id),
  title          TEXT NOT NULL,
  workflow_name  TEXT NOT NULL,
  workflow_json  TEXT NOT NULL,          -- snapshot of the workflow
  input_json     TEXT NOT NULL DEFAULT '{}',
  state          TEXT NOT NULL CHECK (state IN
                   ('running','needs_input','done','failed','cancelled')),
  worktree_path  TEXT NOT NULL DEFAULT '',
  branch         TEXT NOT NULL DEFAULT '',
  rex_window_id  TEXT,
  source         TEXT NOT NULL CHECK (source IN ('ui','cli')),
  created_at     TEXT NOT NULL,
  updated_at     TEXT NOT NULL
);

-- work_items: new columns
--   task_id   INTEGER NOT NULL REFERENCES tasks(id)
--   step_id   TEXT NOT NULL
--   kind      TEXT NOT NULL            -- 'step' | 'conductor'
--   position  INTEGER NOT NULL         -- order inside the task
--   model     TEXT NOT NULL DEFAULT ''
--   gate      TEXT NOT NULL DEFAULT 'none'
--   criteria  TEXT NOT NULL DEFAULT ''
--   state     adds 'blocked', 'awaiting_approval', 'in_review'

CREATE TABLE work_item_needs (
  work_item_id INTEGER NOT NULL REFERENCES work_items(id),
  needs_step   TEXT NOT NULL,
  PRIMARY KEY (work_item_id, needs_step)
);

-- runs: new columns
--   round        INTEGER NOT NULL DEFAULT 1
--   model        TEXT NOT NULL DEFAULT ''
--   base_commit  TEXT NOT NULL DEFAULT ''
--   head_commit  TEXT NOT NULL DEFAULT ''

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

CREATE TABLE comments (
  id           INTEGER PRIMARY KEY,
  work_item_id INTEGER NOT NULL REFERENCES work_items(id),
  round        INTEGER NOT NULL,
  path         TEXT,                     -- NULL for a general comment
  line_start   INTEGER,
  line_end     INTEGER,
  body         TEXT NOT NULL,
  author       TEXT NOT NULL,            -- 'user' | 'conductor'
  state        TEXT NOT NULL,            -- 'draft' | 'sent' | 'resolved'
  created_at   TEXT NOT NULL
);

CREATE TABLE questions (
  id           INTEGER PRIMARY KEY,
  work_item_id INTEGER NOT NULL REFERENCES work_items(id),
  body         TEXT NOT NULL,
  answer       TEXT,
  state        TEXT NOT NULL,            -- 'open' | 'answered' | 'unanswered'
  created_at   TEXT NOT NULL,
  answered_at  TEXT
);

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
```

Notes:

- SQLite cannot change a `CHECK` constraint in place. Migration 002 rebuilds `work_items`.
- Every existing work item gets a task with the workflow `single`, step ID `main`, and the item's own worktree path and branch copied to the task.
- The approved `for_each` list is stored in `tasks.input_json` under the step's ID.

### 13.2 Worker interface

`Command(permissionMode string)` becomes `Command(opts LaunchOptions)`, with `PermissionMode` and `Model`. `Prepare` gains nothing: a review, a question and a conductor input are plain files that the loop writes.

### 13.3 Allowed tools

The MVP launches Claude Code with `--allowedTools=Edit(/.orchestra/result.json)`. Steps need to write `.orchestra/result.json` and `.orchestra/answers/*`; the conductor needs `.orchestra/conductor/*`. The pattern syntax for a directory is to verify.

### 13.4 Git exclude

At project registration the MVP adds `/.orchestra/` to the exclude file. It becomes:

```
/.orchestra/*
!/.orchestra/workflows/
```

Existing projects get the new pattern when `orc` starts.

### 13.5 HTTP API additions

| Method and path | Purpose |
|---|---|
| `GET /api/workflows?project=` | Workflows available to a project |
| `POST /api/workflows/validate` | Validate a workflow body |
| `GET /api/tasks?state=&project=` | List tasks |
| `POST /api/tasks` | Create: `{project, workflow, title, input, source}` |
| `GET /api/tasks/{id}` | Task with its work items, in pipeline order |
| `POST /api/tasks/{id}/cancel` | Cancel the task and its active items |
| `GET /api/items/{id}/artifacts?round=` | Artifacts of a round, without content |
| `GET /api/items/{id}/artifacts/{artifact id}` | One artifact with content; `?diff=prev` for the difference to the previous round |
| `GET /api/items/{id}/changes?round=` | Code change of a round |
| `GET /api/items/{id}/comments` / `POST` / `PATCH /api/comments/{id}` / `DELETE` | Line and general comments |
| `POST /api/items/{id}/questions` | Ask the agent: `{body}` |
| `GET /api/items/{id}/questions` | Questions and answers |
| `GET /api/items/{id}/expansion` / `PUT` | The list the next `for_each` step will create; `PUT` stores the edited list |
| `POST /api/items/{id}/approve` | Approve a human gate |
| `POST /api/items/{id}/request-changes` | Deliver the draft comments as a review |

`POST /api/items` stays and creates a `single` task. New SSE events: `task.created`, `task.updated`, `comment.updated`, `question.updated`.

### 13.6 CLI additions

| Command | Purpose |
|---|---|
| `orc workflow ls [-p <project>]` | List workflows |
| `orc workflow validate <file>` | Check a workflow file |
| `orc task new -w <workflow> "<title>" [-p <project>] [--input key=value ...]` | Create a task. A single `text` input can come from stdin |
| `orc task ls` / `orc task show <id>` | List tasks; show a task as a pipeline |
| `orc task cancel <id>` | Cancel a task |
| `orc artifacts <item id>` | List the artifacts of the current round |
| `orc approve <item id>` | Approve a human gate |
| `orc request-changes <item id> -m "<comment>"` | Request changes with one general comment |
| `orc ask <item id> "<question>"` | Ask the agent |
| `orc retry <id> --model <name>` | Retry with a different model |

Line comments are a UI feature. The CLI covers approval, general comments and questions.

### 13.7 Web UI additions

- **Tasks view.** Each task as a pipeline, left to right: steps, the items of each step, gates between them, the model of each item. The existing board stays, and each card gains the task name and the step. The new states map to columns: `awaiting_approval` shows in Needs you; `blocked` and `in_review` show in a collapsed Waiting column.
- **New task.** Project, workflow picker, title, and the workflow's inputs.
- **Approval screen.** Section 10.3. Opens from a Needs you card or from a gate in the tasks view.
- **Task timeline.** Events of all items of the task, including conductor decisions with their reasons.

### 13.8 Configuration additions

```toml
default_model = ""          # empty: the worker's own default

[workflows]
dir = "~/.orchestra/workflows"

[conductor]
model = ""                  # used when the workflow names none
max_revisions = 2

[artifacts]
max_file_size = "1MB"
```

## 14. Security

- A workflow file is as trusted as a prompt: it decides what agents are told to do. A workflow in a repository comes from whoever can commit to it. The new task dialog shows where the workflow comes from.
- Template values are written into the prompt file. They are never part of a shell command.
- Artifact paths come from glob matches inside the task worktree. A match that resolves outside the worktree, for example through a symbolic link, is ignored.
- Rendered Markdown is sanitized. Raw HTML in an artifact is shown as text.
- The conductor cannot approve a human gate and cannot answer permission prompts.

## 15. Stages

Each stage is usable on its own.

### W0. Spike

Answer and record in `docs/spike-workflows.md`:

1. The four Rex questions of section 9.5.
2. The Claude Code model option and its behaviour with an unknown name (section 12).
3. The allowed-tools pattern for a directory (section 13.3).
4. Can an agent start an OpenSpec workflow from the prompt file, or must Orchestra type the `/opsx:` command at the agent's prompt? If the second, a step needs a `command` field that is typed as is.
5. A permission mode, or allowed-tools set, that lets the conductor read everything and write only its decision file.

### W1. Tasks, static workflows, human gates

Migration 002, workflow loading and validation, tasks, `needs`, one worktree per task, the three new item states, tab per task and pane per step, per-step models, `orc task`, `orc approve`, `orc request-changes`, the tasks view, and a minimal approval screen (artifact list and raw view).

Accept: a three-step workflow with one human gate runs end to end from the UI and from the CLI; each step sees the previous step's files; the steps appear as panes of one Rex tab; each step runs on the model the workflow names; a restart of `orc` at any point loses nothing.

### W2. Review

Snapshots, rendered and diff views, the code change, line comments and reviews, ask the agent.

Accept: the user comments on two lines, requests changes, and sees in the next round which comments were addressed; a question to the agent is answered in the UI and leaves the artifacts unchanged.

### W3. Dynamic splitting

`for_each`, the editable list at the gate before it, sequential execution of the items.

Accept: the OpenSpec workflow of section 5.2 runs end to end with human gates only; removing an entry at the gate removes its work item.

### W4. Conductor

Decisions, the journal, `in_review`, `max_revisions`, escalation, optional answers to subagent questions.

Accept: a conductor gate approves a good round, sends a bad round back with feedback, and hands over to the user after `max_revisions`; every decision and its reason is in the task timeline.

### W5. Parallel items

A worktree per item and a merge back into the task branch. Not designed yet.

## 16. Open questions

| # | Question | Suggestion |
|---|---|---|
| Q1 | Does every work item belong to a task, with plain items as one-step tasks? | Yes: one model, one migration |
| Q2 | When a step is approved, close its pane or keep it? | Close it, so that a tab shows only live steps |
| Q3 | Where does the conductor's block go: a pane of the task tab, a separate tab, or hidden? | A separate "conductor" tab; decisions also in the timeline |
| Q4 | Should items of one step run at the same time (W5), given the cost of merging? | Decide after W3 is in use |
| Q5 | Is the conductor allowed to answer subagent questions by default? | No: off unless the workflow turns it on |
| Q6 | Should a finished task offer to remove its worktree and close its tab? | Yes, as an explicit action |
| Q7 | Are workflows in the repository wanted, given the change to the git exclude pattern? | Yes |

The whiteboard sketch of the Rex tab shows three implement panes working at the same time. That is the W5 picture. Until then one implement pane works and the others wait.

## 17. References

- [SPEC.md](SPEC.md): the MVP, sections 7 to 10 in particular
- [docs/spike.md](docs/spike.md): Rex and Claude Code behaviour that this design relies on
- OpenSpec: https://github.com/Fission-AI/OpenSpec
- Rex shell scripting (`rex run`, `rex split`): https://www.superlogical.com/rex/docs/automate/shell-scripting

## 18. As built

This section is newer than the other sections. If they do not agree, this section is correct.

### 18.1 Decisions on the open questions

| # | Decision |
|---|---|
| Q1 | Yes. A plain item is a task with the built-in workflow `single` |
| Q2 | Keep all panes until the user cleans up the task (`orc task cleanup`) |
| Q3 | A separate tab "Task N: conductor". The decisions are also in the timeline |
| Q4 | Not decided. `parallel` accepts only 1 |
| Q5 | No. A workflow sets `conductor.answers_questions: true` to permit it |
| Q6 | Yes, as an explicit action: it closes the terminals and removes the worktree. The branch stays |
| Q7 | Yes |

Two more decisions of the user:

- **Slots.** An agent at a gate does not occupy a slot of `max_concurrency`. Thus, after a request for changes, the number of agents can be more than the limit for a short time. An agent that waits for an answer of the conductor lends its slot to the conductor.
- **Retry.** The new agent starts in the worktree as it is. Its prompt says that an earlier attempt ended, and with which error.

### 18.2 Rounds and gates

- The runs also have the states `awaiting_approval` and `in_review`.
- A round ends only when the turn of the agent ends. A result file during a turn does not end the round, because the agent can still change files that the next step uses.
- The code change of a round is the difference between two git trees and includes files that are not committed. An agent does not have to commit. The table `changes` stores it with each round.
- If files change after a round ended (for example because the agent did not obey, or because the user talked to it in Rex), `orc` makes a new round. Thus the user always approves what is in the worktree.
- `Approve` and `Request changes` are refused while a question to the agent is open. An agent that does not start to answer in 60 seconds gives the state `unanswered`.
- If the agent is gone when the user requests changes, a new agent starts in the same run and gets the prompt and the review.
- A cancelled item blocks the later steps, as a failed one does. A retry of it, or of the task, continues the task.

### 18.3 Dynamic splitting

- A `for_each` step starts as one item of the kind `expand`. It uses no agent. It makes the work items, or fails with a message; then the user can correct the file and retry it.
- If more than one file matches `from`, the files that this task changed count.
- The list is stored in `tasks.expansions_json`, together with the round that it belongs to. A new round drops a list that the user edited.
- An empty list is permitted. Then the step is complete.

### 18.4 Conductor

- A decision is a work item of the kind `conductor`. The lists of work items do not show it.
- The conductor has only the tools Read, Glob, Grep and Write, and it can write only in `.orchestra/conductor/`. It cannot run commands, thus it gets the code change as a file.
- `max_revisions` counts all the revisions that the conductor requested for an item.
- The user decides if there is no usable decision, if the conductor cannot start, shows a dialog, or does not decide in 10 minutes. The conductor answers 5 questions in one round at most.
- A decision that arrives after its item changed has no effect.

### 18.5 Interfaces

- The tabs of a task are in the Rex session with the name of the project. `orc` finds it without regard to capital letters, or makes it. A task that already has a tab stays in its session. `rex.session` in the config file puts all the projects in one session. One event stream (`rex events --all`) covers all the sessions.
- `runtime.StartSpec` has a `Tab` with a session, a title and the known blocks of the tab. The adapter selects the block to split, and gives all the panes the same width.
- `worker.LaunchOptions` also has `Message` and `Conductor`. The files in `.orchestra/` belong to the package `mailbox`.
- More API routes: `POST /api/tasks/{id}/retry`, `POST /api/tasks/{id}/cleanup`, `GET /api/tasks/{id}/events`. More commands: `orc task retry`, `orc task cleanup`.
- `orc task delete <id>` (`DELETE /api/tasks/{id}?discard=`, event `task.deleted`) removes an ended task from the database, with its terminals and its worktree. Changes that are not committed stop it, unless `--discard` is given. The branch stays. The IDs of deleted tasks and work items are not used again (migration 003, table `last_ids`).
- `orc stop` (`POST /api/stop`) stops the server and waits until it ended.
- An unknown model name does not make the start fail. The agent starts, its first turn ends with an error, and the item goes to `needs_input` with the message.
- Migration 002 first makes a copy of the database: `orc.db.v1.bak`.
- OpenSpec needs no `command` field: the agent starts its skills from the prompt file. The project must permit the skill and the `openspec` commands in `.claude/settings.json`, or the agent asks for permission.
