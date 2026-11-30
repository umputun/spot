---
worth: later
where: pkg/runner/commands.go:prepScript
added: 2026-11-30
---
# a temp dir with a space breaks scripts and sudo push

`prepScript` builds `<shell> -c <path>` with the uploaded script's path unquoted. With
`ssh_temp: "/tmp/Deploy Staging"` or the same `--temp` the shell splits the path, and a multiline
script fails with exit 127. `Wait` and `checkCondition` wrap that command in another `-c %q`, and the
sudo arm of `copyPush` builds `mv -f <tmp> <dst>` unquoted too, so all of them need the change together.
The path sits inside a `-c` string, so it needs quoting for the inner shell as well, and both have to
hold in fish.

The launcher line is from e71b3271 (2023), with no reason recorded. Reproduced on a container in the
review of the security-fixes branch, which made playbook `ssh_temp` reach remote commands.

Related: copypush-does-not-quote-remote-paths.md, and local-run-strips-quoted-shell-wrapper.md, since
`Local.Run` strips the same wrapper. The `[multiline script]` log pattern in `runTaskOnHost` matches
the unquoted path and has to follow.
