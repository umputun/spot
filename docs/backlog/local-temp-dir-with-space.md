---
worth: later
where: pkg/runner/commands.go:prepScript
added: 2026-12-25
---
# a script file fails when the local temp directory has a space

With `--local --temp "/tmp/Deploy Staging"`, a script of two lines fails with exit status 127. A `cond` of two lines that
starts with `!` is worse: the failure counts as a passed condition, so the command it should block runs. Confirmed with
local runs.

`prepScript` puts the path of the script file into `<shell> -c <path>` without quotes, so the shell cuts it at the
space. `config.CheckTempDir` refuses such a path for remote commands only, and a local run has to handle any character.

The fix is to quote the path for the shell that runs it, and the result again for the outer `-c '...'`, in a form that
`Local.Run` can read back.
