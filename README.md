# Orchestra

`orc` runs Claude Code agents in [Rex](https://www.superlogical.com/rex) terminals. You create work items in the browser or on the command line. `orc` starts one agent for each item in its own git worktree, tracks its state, and shows you which agents need an answer.

`orc` is one binary with one SQLite file. See [SPEC.md](SPEC.md) and [SPEC-workflows.md](SPEC-workflows.md) for the design, and [docs/spike.md](docs/spike.md) for the facts about Rex and Claude Code that it uses.

A **workflow** splits one task into steps. Each step has its own agent and model, and between the steps you or a conductor agent can review the work.

## Install

You need macOS or Linux, Rex, Claude Code and git. To build, you also need Go 1.26 and Node 24.

```sh
make build          # makes bin/orc with the web UI
./bin/orc doctor    # checks rex, claude and git
```

`make release` makes the binaries for macOS and Linux in `dist/`.

## Quick start

```sh
orc serve                                    # then open http://127.0.0.1:7433
orc project add shop ~/code/shop             # one time for each repository
cd ~/code/shop
orc add "Fix the login redirect" --prompt "After login, the user must go back to the page they came from."
gh issue view 42 | orc add "Fix issue 42"    # the prompt can come from a pipe
orc ls
```

The first agent in a repository can ask if you trust the folder. Answer in the Rex app, or run `claude` one time in the repository before you start.

## Answer an agent

An item in **Needs you** waits for one of these:

- **A message**: the agent stopped without a result. Send text: `orc reply 3 "Use the second option"`.
- **A question or a permission**: the agent shows a dialog. Look at it with `orc logs 3`, then press the key of an option: `orc reply 3 --key 1`.

Text in reply to a dialog dismisses the dialog first. Thus text refuses a permission request and never approves it. You can also attach to the agent in the Rex app. Each project has a Rex session with its name. `orc` uses the session if it exists (capital letters make no difference), and makes it if not.

## Results

A finished item shows a summary, a branch `orc/task-<id>-<title>` and the number of commits. `orc` does not push or merge. The worktrees stay in `~/.orchestra/worktrees`, and the Rex blocks stay open, until you use `orc task cleanup <task id>`. `orc task delete <task id>` does the same and also removes the task from the list. The branch always stays.

You can stop `orc serve` at any time, with `Ctrl+C` or with `orc stop` from a different terminal. The agents continue in Rex, and `orc` finds them again at the next start.

## Workflows

A workflow is a YAML file in `.orchestra/workflows/` of a repository, or in `~/.orchestra/workflows/` for all the repositories. This example plans a change, makes one work item for each section of the plan, and lets a conductor review each one:

```yaml
name: planned
description: Plan first, then build each part
input:
  idea: { type: text, label: Idea, required: true }
defaults: { model: sonnet, permission_mode: acceptEdits }
conductor: { model: opus, max_revisions: 2 }
steps:
  - id: plan
    model: opus
    prompt: |
      Write docs/plan.md for this idea, with a "## ..." section for each part: {{input.idea}}
    outputs: ["docs/plan.md"]
    gate: human              # you approve, comment or ask
  - id: build
    title: "{{item.title}}"
    needs: [plan]
    for_each: { from: "docs/plan.md", split: markdown_sections, level: 2 }
    prompt: "Build only this part: {{item.title}}\n\n{{item.body}}"
    gate: conductor          # an agent approves, requests changes or asks you
    criteria: The part is complete and has tests.
```

```sh
orc workflow validate .orchestra/workflows/planned.yaml
orc task new -w planned "Dark mode" --input idea="Add a dark mode"
orc task show 1
```

All the steps of a task work in one worktree, one after the other. In Rex, a task has one tab with a pane for each step. See [SPEC-workflows.md](SPEC-workflows.md), section 5, for all the fields and an example with OpenSpec.

When an item is in **Needs approval**, open it in the browser. There you can read the files, see what changed, comment on lines, answer the open questions of the agent, ask it something, and change the list of the next work items. The buttons above the review show and hide its panes. The command line has the short form:

```sh
orc artifacts 3
orc ask 3 "Why did you select this library?"
orc request-changes 3 -m "Use the standard library"
orc approve 3
```

After a failure, `orc retry 3 --model opus` starts a new agent, which continues in the same files.

## Configuration

`~/.orchestra/config.toml`. All the keys are optional. These are the defaults:

```toml
addr            = "127.0.0.1:7433"
tick_interval   = "5s"
max_concurrency = 2
idle_timeout    = "30m"
default_model   = ""                 # empty: the default of Claude Code

[workflows]
dir = "~/.orchestra/workflows"

[conductor]
model         = ""                   # if the workflow names none
max_revisions = 2                    # then you must decide

[artifacts]
max_file_size = "1MB"                # larger files have no preview

[rex]
bin             = "rex"
session         = ""                 # empty: a session for each project, with its name
command_timeout = "10s"

[worker.claude_code]
bin                     = "claude"
default_permission_mode = "manual"   # asks before risky actions
```

`ORCHESTRA_HOME` changes the directory, and `ORCHESTRA_ADDR` or `--addr` changes the address.

## Security

`orc` has no authentication. It accepts only loopback addresses, and it refuses requests from other web sites. Agents run with your own privileges, and a worktree is not a sandbox.

## Development

```sh
make test                      # vet and unit tests
make test-rex                  # tests against the real Rex server
cd web && npm run dev          # UI with live reload; needs a running orc serve
```
