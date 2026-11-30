---
worth: later
where: pkg/runner/commands.go:prepScript
added: 2026-11-30
---
# --temp with a space or a shell character breaks scripts and skips cond

`prepScript` uploads the script over SFTP to the literal path and then builds `<shell> -c <path>` with the
path unquoted. With `--temp='/tmp/Deploy Staging'` the shell splits the path, with `~` or `$HOME` it
expands it to another place, and `;`, `&`, `'` or `(` break the command. A multiline script fails with an
error. A multiline `cond` does not: `checkCondition` reads the failure as not passed and the command is
skipped, and by the code an inverted `cond` runs the command it should skip.

A playbook `ssh_temp` is checked on load, so only `--temp` and `SPOT_TEMP` reach this. They have no such check
because they also apply to local commands, where Windows paths work. `Wait` and `checkCondition` wrap
the command in another `-c %q`, and the sudo arm of `copyPush` builds `mv -f <tmp> <dst>` unquoted, so
all of them need the change together. The path sits inside a `-c` string, so it needs quoting for the
inner shell as well, and both have to hold in fish. Quoting does not help `~` and `$HOME`, SFTP does not
expand them.

The launcher line is from e71b3271 (2023), with no reason recorded. Reproduced on a container through
`ssh_temp`, before its check, in the review of the security-fixes branch.

Related: copypush-does-not-quote-remote-paths.md, and local-run-strips-quoted-shell-wrapper.md, since
`Local.Run` strips the same wrapper. The `[multiline script]` log pattern in `runTaskOnHost` matches
the unquoted path and has to follow.
