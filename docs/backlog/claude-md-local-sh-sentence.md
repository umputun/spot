---
worth: yes
where: CLAUDE.md
added: 2026-12-25
---
# CLAUDE.md is wrong on which local commands run in sh, once PR 411 is merged

https://github.com/umputun/spot/pull/411 changes the bullet on generated shell commands to say that local runs use
`sh -c` when the shell is `sh`. Drop this item if the PR is closed without a merge.

`Local.Run` picks `sh` only when the text of the command starts with `sh -c`. That is a one-line `script`, `cond`, `wait`
or `on_exit` without sudo, or a script file under `--local --shell sh`. `line`, `echo` without sudo, `on_error`, the
helper commands of `copy` and everything with sudo go through `$SHELL`, which can be fish, whatever `local_shell` is.

Correct the sentence to say that.
