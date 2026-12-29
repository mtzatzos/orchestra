# Orchestra: MVP specification

| | |
|---|---|
| Status | v0.2: MVP implemented, corrected with the results of the spike ([docs/spike.md](docs/spike.md)) |
| Date | 2026-12-28 |
| Later changes | [SPEC-workflows.md](SPEC-workflows.md) adds tasks, workflows and gates. It replaces the parts about worktrees, item states and the database here |
| Binary / CLI | `orc` |

## 1. Summary

Orchestra is an agent orchestration platform built around Superlogical's Rex. A single Go binary, `orc`, keeps a queue of work items in SQLite, runs a reconcile loop every few seconds, starts one Claude Code agent per work item inside a Rex block, tracks each agent's state, and shows everything in a web UI. Work items are created from the UI or from the CLI, both through the same HTTP API.

Rex is the runtime: it owns the terminal sessions the agents live in, keeps them alive across restarts, and lets a human attach to any agent from the Rex app. Orchestra is the control plane on top: what should run, what is running, what needs a human, and what finished.

## 2. Goals and non-goals

### Goals

- Create a work item and have an agent start on it within one tick, with no manual steps.
- Run several agents in parallel, each isolated in its own git worktree and Rex block.
- Show the live state of every item: queued, running, needs input, done, failed.
- Let a human answer a blocked agent from the UI or the CLI.
- Survive a restart of `orc` without losing or duplicating running work.
- Ship as one binary that runs on one machine with no services to install besides Rex, Claude Code and git.

### Non-goals for the MVP

- Agent roles, hierarchies, or agent-to-agent messaging.
- Dependencies between work items (DAGs, pipelines).
- Scheduling across several hosts or Rex servers.
- External work sources (Jira, GitHub issues, webhooks).
- Multi-user access, authentication, or remote exposure.
- Pushing branches, opening pull requests, or merging.
- Workers other than Claude Code.

Section 18 lists how each of these is expected to slot in later.

## 3. Decisions

| Area | Decision | Notes |
|---|---|---|
| Language | Go | One static binary: server, loop and CLI |
| Storage | SQLite, WAL mode | `modernc.org/sqlite` (pure Go, no cgo) |
| Frontend | React + Vite + TypeScript | Built to static files, embedded with `go:embed` |
| Runtime | Rex, driven through its CLI with `--json` | Behind a `Runtime` interface |
| Worker | Claude Code, interactive, in a Rex block | Behind a `Worker` interface |
| Central loop | Deterministic code, not an LLM | Judgement lives in the workers |
| Work item sources | Web UI and `orc` CLI | Both call the HTTP API; nothing else writes to the database |
| Projects | Registered projects | Confirmed 2026-12-28 |
| Network | Binds to `127.0.0.1` only | No auth in the MVP |

## 4. Concepts

- **Project**: a registered git repository that work items target.
- **Work item**: one task for one agent: a title, a prompt and a project. The unit shown on the board.
- **Run**: one attempt at a work item. A retry creates a new run. A run owns a git worktree, a branch and a Rex block.
- **Event**: an append-only record of something that happened to a work item or run. Feeds the timeline and the SSE stream.
- **Runtime**: where agents execute. Rex is the only implementation.
- **Worker**: the agent program a run launches. Claude Code is the only implementation.
- **Signal**: a normalized notification about a run (`turn_started`, `turn_ended`, `needs_input`, `idle`, `exited`).

## 5. Architecture

```
  Web UI (browser)        orc CLI
        \                   /
         \   HTTP + SSE    /
          v               v
  +-----------------------------------------------+
  | orc serve (one process)                       |
  |                                               |
  |  HTTP API ---+                                |
  |              v                                |
  |           SQLite  <--- Reconcile loop         |
  |                           |      ^            |
  |                           v      | signals    |
  |                        Rex adapter            |
  +---------------------------|------^------------+
                 rex CLI      |      |  rex events
                              v      |
  +-----------------------------------------------+
  | Rex server (persistent sessions)              |
  |   one session for each project                |
  |     block: Claude Code, run 12, worktree A    |
  |     block: Claude Code, run 13, worktree B    |
  +-----------------------------------------------+
```

### Concurrency model

- **Loop goroutine**: the only writer of run and work item state. It selects on a ticker and on a signals channel.
- **Signal source**: the Rex event reader, a goroutine that pushes normalized signals onto the channel.
- **HTTP handlers**: read from SQLite directly, and add projects and queued items. Mutations that change run state (reply, cancel, retry) are sent to the loop as commands, so there is one place where state transitions happen.
- **SQLite** is the only shared state. No in-memory state is authoritative.

## 6. Data model

All timestamps are UTC, ISO 8601 text. The database lives at `~/.orchestra/orchestra.db`.

The schema is in [internal/store/migrations](internal/store/migrations). The tables are `projects`, `work_items`, `runs` and `events`. The important rules:

- A partial unique index permits at most one active run per work item.
- `runs.needs_input_kind` is `message` (the turn ended without a result), `question` or `permission` (an open dialog). `runs.needs_input_detail` is the text that the agent reported.
- `runs.turn_started_at` is the time of the first turn. Before it, `idle` means only that the agent starts up.
- `runs.commits` is the number of commits on the branch when the run finished.
- A removed project keeps its row with `removed_at`, because the history of its items refers to it. Its name is free again.

Migrations are embedded SQL files applied in order, tracked with `PRAGMA user_version`.

## 7. State machine

### Work item states

| State | Meaning |
|---|---|
| `queued` | Waiting for a free slot |
| `running` | An agent is working |
| `needs_input` | The agent stopped and is waiting for a human (question or permission) |
| `done` | The agent reported success |
| `failed` | The agent reported failure, exited without a result, or could not be started |
| `cancelled` | A human cancelled it |

### Transitions

| From | To | Trigger |
|---|---|---|
| (new) | `queued` | Item created through the API |
| `queued` | `running` | Loop claims it and creates a run |
| `running` | `needs_input` | `needs_input` signal, or `turn_ended` with no result file |
| `needs_input` | `running` | `turn_started` signal. A reply causes this signal; the reply itself does not change the state |
| `running` / `needs_input` | `done` | Result file with `status: "success"` |
| `running` / `needs_input` | `failed` | Result file with `status: "failed"`, block exited without a result, dispatch error, or run lost |
| `queued` / `running` / `needs_input` | `cancelled` | Cancel command |
| `failed` / `cancelled` | `queued` | Retry command (creates the next attempt) |

Every transition writes an event row in the same transaction as the state change. Any transition not in this table is rejected.

## 8. The reconcile loop

The loop wakes on two things: the ticker (`tick_interval`, default 5s, the "every x seconds") and incoming signals. Signals are applied as they arrive, so the UI updates without waiting for a tick. The tick does the work that has no signal.

### One tick

0. **Check Rex.** If Rex cannot be reached, nothing is known about the agents. The tick changes no state and claims nothing.
1. **Reconcile active runs.** For each run in `starting`, `running` or `needs_input`:
   - Result file present and valid: finish the run (`succeeded` or `failed`) and the item.
   - Block no longer alive and no result file: run `failed`, item `failed`, reason "agent exited without a result".
   - In `running`, no activity for longer than `idle_timeout` (default 30m): write a `stalled` event once. The MVP does not kill stalled agents.
2. **Claim.** `free = max_concurrency - active runs`. In one transaction, pick up to `free` queued items ordered by priority (high first) then age, set them to `running`, and insert a run row in `starting` with a deterministic label `orc-run-<run id>`.
3. **Dispatch.** For each claimed run:
   1. Create the worktree and branch (section 10.1).
   2. Let the worker prepare its files.
   3. Start the block through the runtime and store the returned session, window and block IDs.
   4. Move the run to `running`.
   On any error: run `failed`, item `failed`, with the error stored. There is no automatic retry in the MVP.

### Startup recovery

The first tick that reaches Rex does the recovery:

- For each run in `running` or `needs_input`: check the block is alive. If it is, carry on. If it is gone, apply the normal rule (result file decides, otherwise `lost` and item `failed`).
- For each run in `starting` (the process died mid-dispatch): look the block up by its deterministic label. If it exists, adopt it. If not, dispatch again from step 3.1, reusing the worktree if it was already created.

Rex sessions outlive `orc`, so a restart should lose nothing and start nothing twice.

### Invariants

- One active run per work item (enforced by a unique index).
- The loop is the only writer of run state. A lock file permits only one `orc serve` per home directory.
- Dispatch is idempotent per run ID: same label, same worktree path, same branch name.

## 9. Rex runtime adapter

### Interface

The interface is in [internal/runtime/runtime.go](internal/runtime/runtime.go): `Ping`, `Start`, `Find`, `Status`, `Say`, `Press`, `Capture`, `Close` and `Signals`. The adapter hides the Rex session: it finds or creates the session when necessary. An error always means "Rex could not answer", and never "the block is gone".

### Mapping to Rex

Verified in the spike with Rex server 1.0.1:

| Operation | Rex command |
|---|---|
| Find the session | `rex ls --json`, compare `.sessions[].label` |
| Create session | `rex new <name> --json` (ID at `.session_id`) |
| Start a block | `rex run -s <session> --label <label> -c <dir> --focus=false --keep-open --json -- <argv...>` (IDs at `.block_ids[0]`, `.window_id`) |
| Find a block by label | `rex block ls -s <session> --json` |
| Is it alive | `rex block call -s <session> -b <block> process`: `last_exit` is set after the end |
| Current status | `rex block call -s <session> -b <block> program_status` |
| Type a message | `rex send -s <session> -b <block>` with the text on stdin, then `rex send-key ... enter` |
| Send a key | `rex send-key -s <session> -b <block> ctrl+c` |
| Read the screen | `rex capture -s <session> -b <block> --trim --format text` (or `html`) |
| Stream events | `rex events --all --json` (one JSON object per line) |
| Close a block | `rex block close <block> -s <session>` |

Exit status 3 means that the target does not exist. Labels are not unique in a session.

The full method list is discoverable from the server itself with `rex api list --json` and `rex api describe <method> --json`, which is the likely route to a direct API client after the MVP.

### Rules for the adapter

- Store and use block IDs, never labels, once a block exists. Labels are only for adoption after a crash.
- Always pass `--json` and decode into typed structs. Unknown fields are ignored; missing required fields are an error surfaced in the run.
- Every command gets a context timeout (default 10s).
- The event reader restarts with backoff if the `rex events` process exits or the session is destroyed, and the next tick reconciles anything missed in between.

### Rex behaviours the design depends on

- Commands are not parsed by a shell, so the adapter passes an argv and never builds a shell string.
- Commands run with the login shell's environment, so `PATH` applies but aliases do not.
- Capture of a full-screen program returns only what is on screen, and scrollback is capped. This is why results come from a file and not from the terminal (section 10.3).
- Rex identifies callers by the connection mechanism, with no finer-grained authorization yet. Anything that can run `rex` controls the whole server.

## 10. Claude Code worker

The interface is in [internal/worker/worker.go](internal/worker/worker.go). It gives the command to launch, the files to prepare, the permission modes, the key that dismisses a dialog, and the result.

### 10.1 Worktree

- Path: `~/.orchestra/worktrees/<project>/<item id>-<attempt>`
- Branch: `orc/<item id>-<slug of title>` (suffix `-<attempt>` from the second attempt on)
- Created with `git worktree add -b <branch> <path> <base_branch>` from the project's repo.
- At project registration, `/.orchestra/` is added to the repo's `.git/info/exclude`, so worker files never show up as changes.
- The MVP does not fetch before branching and does not delete worktrees. `orc` only reports where they are.

### 10.2 Launch

`Prepare` writes into the worktree:

- `.orchestra/prompt.md`: the work item's prompt followed by the standard footer below.

It also removes an old `.orchestra/result.json`.

`Command` returns an interactive Claude Code invocation whose initial message is short and fixed:

```
claude --permission-mode <mode> "--allowedTools=Edit(/.orchestra/result.json)" "Read .orchestra/prompt.md and carry out the task described there."
```

Claude Code runs interactively, not headless, so a human can attach to the block in the Rex app and the reply flow works. The allowed tool lets the agent report its result without a permission prompt.

Standard prompt footer:

```
## How to finish

- Work only inside this directory. Commit your work to the current branch. Do not push.
- If you need a decision or information from a human, ask and stop.
- When the task is complete, or you are certain it cannot be completed, write
  .orchestra/result.json with the Write tool, in this shape, and then stop:
  {"status": "success" | "failed", "summary": "<what you did or why it failed>"}
```

### 10.3 Result contract

`.orchestra/result.json`:

```json
{ "status": "success", "summary": "Added retry with backoff to the uploader; 4 tests added." }
```

- `status` is `success` or `failed`. Anything else, or invalid JSON, counts as no result yet until the block exits, and then as a failure.
- Orchestra derives the branch name and commit count from git itself, not from the agent.

### 10.4 Signals

The source is the Rex program status (`program_status_changed` block events), which Claude Code reports with no setup. Claude Code hooks are not necessary.

| Signal | Rex | Effect |
|---|---|---|
| `turn_started` | `working` | Run and item to `running` |
| `turn_ended` | `done`, `error` | Result file present: finish. Absent: `needs_input` (kind `message`) |
| `needs_input` | `blocked` with a kind | Run and item to `needs_input`, with the kind and the detail |
| `idle` | `idle` | After the first turn: the same as `turn_ended`. Before it: the agent starts up |
| `exited` | `child_exited`, `block_closed` | Result file decides; absent means `failed` |

A signal that is older than the last activity of the run is ignored. The poll of each tick (section 8) finds missed signals.

### 10.5 Permissions

- Each work item has a `permission_mode`, passed to Claude Code. The default is `manual`, which asks before risky actions. The option is always explicit, because the user settings of Claude Code can select a different mode.
- Permission prompts surface as `needs_input` with kind `permission` and are answered with a key, or by attaching in the Rex app.
- Orchestra never defaults to a mode that skips permission checks. Choosing one is an explicit per-item setting.

### 10.6 Replies

A reply is text or keys, not both.

- **Text** is a message to the agent. If a dialog is open, Orchestra first dismisses it with Escape, and sends the text only after the dialog closed. Text in an open dialog can select an option that the human did not choose. Thus text refuses a permission request and never approves it.
- **Keys** go to the terminal as they are (`0`-`9`, `enter`, `escape`, arrows, `tab`, `space`). They select an option of a dialog.
- A dialog before the first turn, such as the folder trust prompt, accepts only keys. Escape would end the agent. Orchestra never answers the trust prompt by itself.

## 11. HTTP API

JSON over HTTP on `127.0.0.1:7433` by default. Errors use `{"error": {"code": "...", "message": "..."}}`.

| Method and path | Purpose |
|---|---|
| `GET /api/health` | Liveness |
| `GET /api/status` | Loop status: last tick, active runs, capacity, Rex reachable, permission modes |
| `GET /api/projects` | List projects |
| `POST /api/projects` | Register a project: `{name, repo_path, base_branch?}` |
| `DELETE /api/projects/{id}` | Remove a project with no active items |
| `GET /api/items?state=&project=` | List work items |
| `POST /api/items` | Create: `{project, title, prompt, priority?, permission_mode?, source}` |
| `GET /api/items/{id}` | Item with its runs |
| `GET /api/items/{id}/events` | Timeline |
| `GET /api/items/{id}/terminal?format=text\|html` | Current terminal capture of the active or last run |
| `POST /api/items/{id}/reply` | `{text}` or `{keys: [...]}` (section 10.6) |
| `POST /api/items/{id}/cancel` | Cancel |
| `POST /api/items/{id}/retry` | Requeue a failed or cancelled item |
| `GET /api/stream` | Server-sent events |

Requests with a `Host` header that is not a loopback name, and requests from other origins, get status 403. Bodies must be `application/json`.

### SSE events

`item.created`, `item.updated`, `run.updated`, `event.appended`, `status.updated`. Each carries the full updated object, so the client replaces its copy and needs no merge logic. On reconnect the client refetches lists.

### Cancel semantics

Cancel on an active run sends `ctrl+c` to the block, then closes the block, then marks run and item `cancelled`. The worktree and branch are kept.

## 12. CLI

`orc` is a thin client of the HTTP API for everything except `serve`, `doctor` and `version`. The server address comes from `--addr`, then `ORCHESTRA_ADDR`, then the config file.

| Command | Purpose |
|---|---|
| `orc serve` | Run the API, loop and UI. Flags: `--addr`, `--tick`, `--max-concurrency` |
| `orc project add <name> <repo-path> [--base main]` | Register a project |
| `orc project ls` / `orc project rm <name>` | List or remove projects |
| `orc add "<title>" [-p <project>] [--priority <n>] [--permission-mode <mode>]` | Create a work item. Prompt from `--prompt`, `--file <path>`, or stdin |
| `orc ls [--state <s>] [-p <project>] [--json]` | List items |
| `orc show <id> [--json]` | Item, runs and timeline |
| `orc logs <id> [-f]` | Terminal capture of the item's run; `-f` refreshes |
| `orc reply <id> "<text>"` / `orc reply <id> --key <key>` | Answer a blocked agent (section 10.6) |
| `orc cancel <id>` / `orc retry <id>` | Cancel or requeue |
| `orc doctor` | Check `rex`, `claude` and `git` are on PATH and the Rex server is reachable |
| `orc version` | Print version |

Conveniences:

- When the current directory is inside a registered project's repo, `-p` defaults to that project.
- `orc add` reads the prompt from stdin when it is piped, so other tools and agents can create work: `gh issue view 42 | orc add "Fix issue 42"`.
- `--json` output is stable and intended for scripts.

## 13. Frontend

A single-page app served by `orc serve` at `/`.

- **Board.** Columns: Queued, Running, Needs you, Done, Failed. Cancelled items are hidden behind a filter. Cards show title, project, age and, for Needs you, the kind (message, question or permission). Live through SSE.
- **Item detail.** Opens beside the board: prompt, state, runs, event timeline, and a terminal snapshot refreshed every few seconds while the run is active. Actions: Reply (shown when the item needs input), Cancel, Retry. Shows the worktree path and branch.
- **New item.** Project picker, title, prompt, optional priority and permission mode.
- **Projects.** List, add and remove registered projects.
- **Status bar.** Loop heartbeat, active runs out of capacity, and whether Rex is reachable.

The UI is the control plane, not a terminal. To watch or drive an agent directly, the user attaches in the Rex app.

Stack: React, Vite, TypeScript, TanStack Query for fetching, plain CSS. No component library in the MVP.

## 14. Configuration

`~/.orchestra/config.toml`, all keys optional. `ORCHESTRA_HOME` overrides the directory.

```toml
addr            = "127.0.0.1:7433"
tick_interval   = "5s"
max_concurrency = 2
idle_timeout    = "30m"

[rex]
bin     = "rex"
session = ""             # empty: one session for each project, with its name
command_timeout = "10s"

[worker.claude_code]
bin = "claude"
default_permission_mode = "manual"
```

Precedence: flags, then environment, then config file, then defaults.

Directory layout under `~/.orchestra/`: `orchestra.db`, `config.toml`, `orc.lock`, `worktrees/`, `logs/`.

## 15. Repository layout

```
cmd/orc/            main package
internal/app/       wiring: config, store, loop, api
internal/config/    config file, environment, defaults
internal/domain/    types and the state machine (no I/O)
internal/store/     SQLite access and embedded migrations
internal/loop/      reconcile loop, commands, signals
internal/runtime/   Runtime interface
internal/runtime/rex/        Rex CLI adapter
internal/worker/    Worker interface
internal/worker/claudecode/  Claude Code worker
internal/gitx/      worktree and branch helpers
internal/api/       HTTP handlers and SSE
internal/cli/       command definitions (cobra)
web/                React app; build output embedded into the binary
docs/               spike notes and decisions
SPEC.md
```

Dependencies are kept small: the standard library for HTTP and logging (`net/http`, `log/slog`), `modernc.org/sqlite`, `spf13/cobra`, and a TOML parser.

Testing: the state machine and loop are tested against a fake `Runtime` and fake `Worker`, with an in-memory SQLite database. The Rex adapter has a small integration suite that runs only when `rex` is available.

## 16. Security

- The server has no authentication. It refuses to start on an address that is not loopback, and it refuses cross-origin requests and unknown `Host` headers, because a web page can otherwise reach a local server. It must not be exposed on a network interface. Remote access, if wanted, goes through an SSH tunnel or Tailscale.
- Agents run with the user's own privileges. Isolation is per worktree, which protects other work items from each other but is not a sandbox.
- Prompts are passed to the agent through a file, never interpolated into a shell command.
- The default permission mode asks before risky actions (section 10.5).
- Because Rex has no finer-grained authorization yet, `orc` has full control of the Rex server it talks to. Run it against a Rex server you are happy for it to control.

## 17. Milestones

### M0. Spike (done; see `docs/spike.md`)

Answer, and record in `docs/spike.md`:

1. Can Go start Claude Code in a Rex block with `rex run --json` and get stable IDs back?
2. Does Claude Code report status through Rex program status events? If so, which states appear for: working, permission prompt, question, turn finished?
3. If not, do Claude Code hooks cover the same four signals reliably?
4. Does `rex send --submit` deliver a reply to an idle Claude Code session and to a permission prompt?
5. Which Rex commands list blocks, find one by label, report liveness, and close a block?
6. What does `rex events --json` emit when the process in a block exits?

Exit: the signal source (A, B or both) is chosen and section 9's "to verify" list is closed.

### M1. Headless core

Store and migrations, state machine, loop, Rex adapter, Claude Code worker, and `orc serve`, `project add/ls`, `add`, `ls`, `show`.

Accept: `orc add` on a registered project starts an agent within one tick; on success the item becomes `done` with a summary and a branch containing commits; two items run in parallel in separate worktrees.

### M2. Human in the loop and recovery

Signals, `needs_input`, `reply`, `cancel`, `retry`, `logs`, startup recovery.

Accept: an agent that asks a question moves to `needs_input` and resumes after `orc reply`; killing `orc` mid-run and restarting neither loses nor duplicates the run; a cancelled item's block is gone and its worktree remains.

### M3. API surface and web UI

Full API, SSE, board, item detail, new item, projects, status bar, embedded build.

Accept: everything in M1 and M2 can be done from the browser, and the board updates without a refresh.

### M4. Hardening

`orc doctor`, clear errors when `rex`, `claude` or `git` is missing, README with install and quick start, release build for macOS and Linux.

### MVP definition of done

1. A work item created in the UI or with `orc add` starts in its own Rex block and worktree within one tick.
2. The board shows its true state without a manual refresh.
3. A blocked agent can be answered from the browser or the CLI.
4. Finished items show a summary, a branch and a commit count.
5. Restarting `orc` mid-run changes none of the above.
6. One binary, one SQLite file, no other services.

## 18. After the MVP

The two interfaces and the single write path are where later features attach:

| Later feature | Where it attaches |
|---|---|
| Other agents (Codex and others) | New `Worker` implementations |
| Other runtimes or remote Rex servers | New `Runtime` implementations, plus a host field on runs |
| External sources (Jira, GitHub) | Importers that call `POST /api/items` |
| Dependencies between items | A `blocked_by` relation checked in the claim step |
| Planner or triage agent | A worker type whose result creates work items through the API |
| Push and pull request | A post-success step on the run |
| Auth and remote access | Middleware on the API |

## 19. Open questions

| # | Question | Current assumption |
|---|---|---|
| Q3 | When an item finishes, keep the Rex block open for inspection or close it? | Keep it; add a cleanup command later |
| Q4 | Should worktrees be removed when an item is done or cancelled? | No; kept until a cleanup command exists |
| Q5 | Fetch the base branch before creating a worktree? | No; branch from the local base branch |
| Q6 | Default `max_concurrency`? | 2 |

## 20. References

Rex documentation used for section 9 (read 2026-12-27; Rex server 1.0.1). Where it does not agree with `docs/spike.md`, the spike is correct for this version:

- Product overview: https://www.superlogical.com/rex
- Shell scripting: https://www.superlogical.com/rex/docs/automate/shell-scripting
- Server API: https://www.superlogical.com/rex/docs/automate/server-api
- Program Status Protocol: https://www.superlogical.com/rex/docs/build/program-status
- CLI reference (not yet read in full): https://www.superlogical.com/rex/docs/reference/cli
- Events reference (not yet read in full): https://www.superlogical.com/rex/docs/reference/events

The Claude Code flags in section 10 were checked with version 2.1.358.
