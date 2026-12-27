# M0 spike: results

Date: 2026-12-28. Rex server 1.0.1, Claude Code 2.1.358, macOS. The tests used live agents in a separate Rex session.

## Answers

1. **Can Claude Code start in a Rex block with stable IDs?** Yes. `rex run --json` returns `.window_id` and `.block_ids[0]`.
2. **Does Claude Code report its status through Rex?** Yes, with no setup in the worktree.

   | Situation | `state` | `kind` | `msg` |
   |---|---|---|---|
   | Startup, before the first turn | `idle` | | |
   | Folder trust prompt | `blocked` | `permission` | `trust this folder` |
   | Works | `working` | | |
   | Question dialog | `blocked` | `question` | `answer: Tea or coffee? (Tea · Coffee)` |
   | Permission prompt | `blocked` | `permission` | `approve Bash: touch …` |
   | Turn finished | `done` | | |
   | Dialog dismissed with Escape | `idle` | | |

   Thus `idle` is the end of a turn only after a turn started.
3. **Are hooks necessary?** No. **The signal source is A, Rex program status, only.**
4. **How does a reply arrive?** `rex send --submit` does not exist in Rex 1.0.1. Use `rex send` with the text on stdin, then `rex send-key enter`.
   - At the prompt, text works, also with more than one line.
   - **In a dialog, text is not safe.** The text "water please" and Enter selected the option "Tea".
   - Escape closes a question or refuses a permission request. After that, text works as a normal message.
   - The digit of an option selects it. "1" approves a permission request.
   - The default option of the trust prompt is "No, exit". Enter alone ends the agent.
5. **Which commands inspect and close blocks?**
   - List, and find by label: `rex block ls -s <session> --json`. Labels are not unique.
   - Alive: `rex block call -s <session> -b <block> process`. A program that ended has `last_exit`.
   - Status: `rex block call -s <session> -b <block> program_status`.
   - Close: `rex block close <block> -s <session>`.
   - Exit status 3 means that the target does not exist. Exit status 4 means that there is no server.
   - Give `-s` always. Without it, Rex did not find a block of another session.
6. **What does the event stream send at the end of a process?** A `block_event` with the name `child_exited`, and `block_closed` when the block closes. After `session_destroyed`, `rex events` continues to run and sends nothing more. The reader must stop it.

## Other results

- Claude Code asks for trust one time for each repository. The answer applies to all the worktrees of that repository.
- `--permission-mode manual` is the mode that asks before risky actions. Without the option, the user settings select the mode.
- `--allowedTools=Edit(/.orchestra/result.json)` lets the agent report its result without a permission prompt, if it uses the Write tool.
