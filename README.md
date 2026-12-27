# Orchestra

`orc` runs Claude Code agents in [Rex](https://www.superlogical.com/rex) terminals. You create work items in the browser or on the command line. `orc` starts one agent for each item in its own git worktree, tracks its state, and shows you which agents need an answer.

`orc` is one binary with one SQLite file. See [SPEC.md](SPEC.md) for the design and [docs/spike.md](docs/spike.md) for the facts about Rex and Claude Code that it uses.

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

Text in reply to a dialog dismisses the dialog first. Thus text refuses a permission request and never approves it. You can also attach to the agent in the Rex app, in the session `orchestra`.

## Results

A finished item shows a summary, a branch `orc/<id>-<title>` and the number of commits. `orc` does not push, merge or delete anything. The worktrees stay in `~/.orchestra/worktrees`, and the Rex blocks stay open.

You can stop `orc serve` at any time. The agents continue in Rex, and `orc` finds them again at the next start.

## Configuration

`~/.orchestra/config.toml`. All the keys are optional. These are the defaults:

```toml
addr            = "127.0.0.1:7433"
tick_interval   = "5s"
max_concurrency = 2
idle_timeout    = "30m"

[rex]
bin             = "rex"
session         = "orchestra"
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
