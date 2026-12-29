# W0 spike: results

Date: 2026-12-28. Rex server 1.0.1, Claude Code 2.1.358, OpenSpec 1.14.0, macOS. The tests used live agents in a separate Rex session and a temporary repository.

## Rex tabs and panes (section 9.5)

1. **How does `rex split` name the block to split?** With `-b <block>`. It accepts `-s`, `-c`, `--label`, `--focus=false`, `--keep-open` and `--json`, the same as `rex run`. The direction is `--split right|left|above|below`. The new block ID is in `.block_ids[0]`. The output has **no** `window_id`, thus the caller must read it from `rex block ls`. A block that is gone gives exit status 3.
2. **How is the title of a tab set?** `rex window rename -s <session> <window> <label>`. A label has 128 characters at most and no control characters.
3. **What is the layout after a pane closes?** The other panes fill the space. When you split the last pane again and again, each pane gets half of the pane before it: 1/2, 1/4, 1/8. Thus Orchestra must tile the panes again. `rex api call session.resize_pane` sets the ratio of the split between two blocks. With the ratio 1/(panes on the two sides) all the panes are equal.
4. **Is `window_id` stable?** Yes, when panes are added and removed.

## Models (section 12)

The option is `--model <name>`. With an unknown name, Claude Code **starts**, and the first turn ends with the Rex state `error` and the message "There's an issue with the selected model (…)". The process does not end and shows no dialog. Thus the item goes to `needs_input`, not to a failed dispatch. The message must be shown to the user.

## Permitted tools (section 13.3)

- `Edit(/.orchestra/answers/**)` permits each file in the directory, for the Write tool too. Two or more rules are separated with a comma. Other files still show a permission prompt.
- **The conductor.** `--permission-mode dontAsk` with a list of permitted tools is not sufficient: `touch bash.txt` through Bash was permitted. With `--tools=Read,Glob,Grep,Write` there is no Bash tool, and the agent could write only its decision file. A write to a different file was refused without a prompt.
- The conductor has no Bash, thus it cannot run `git diff`. Orchestra must give it the code change as a file.

## OpenSpec (section 15, W0 question 4)

An agent can start an OpenSpec workflow from the prompt file. `openspec init --tools claude` installs skills, and the text "Use the OpenSpec propose workflow" made the agent start the skill `openspec-propose`. A `command` field is not necessary.

- The files that `openspec init` writes must be **committed**, because the agent works in a new worktree.
- In the modes `manual` and `acceptEdits` the agent asks for permission to use the skill and to run `openspec`. Permission rules in the committed `.claude/settings.json` of the project prevent this.
