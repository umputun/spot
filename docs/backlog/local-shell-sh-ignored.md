---
worth: later
where: pkg/executor/local.go:Run
added: 2026-12-13
---
# a single-line local command runs in $SHELL when local_shell is sh

`Local.Run` picks the shell with `shell()`, strips the `sh -c '...'` wrapper, and calls `shell()` again. The prefix
is gone by then, so the body runs in `$SHELL`. With `local_shell: sh`, or `--local` with `--shell sh` or
`ssh_shell: sh`, a `for` loop fails when `$SHELL` is fish, and zsh doesn't split an unquoted `$LIST`. The reverse
happens too: with `SHELL=/bin/bash`, a body that itself starts with `sh -c` runs in `sh`. A full path such as
`/bin/bash` is stripped only when it equals `$SHELL`, so apart from such a body the right shell runs. Script files and
sudo are not affected.

`prepScript` in `pkg/runner/commands.go` has a rule for this, so that its fish check sees the shell that really runs. The fix
has to remove that rule too.

The fix is to call `shell()` once, before the strip. It changes which shell runs existing commands: a playbook that
has `sh` set but uses zsh or fish syntax works today and would break, so it goes in its own change with its own
release note. Reproduced while reviewing the single-line quoting fix.
