---
worth: maybe
where: pkg/config/command.go:scriptFile
added: 2026-12-12
---
# a multi-line script under fish goes on after a failed line and reports success

`scriptFile` starts a script with `set -e` so it stops at the first failed line. fish has no such option: its
`set -e` erases a variable, and with no name it only prints an error. A `local: true` command run where `$SHELL` is
fish gets a fish shebang, so a script of `echo one`, `false`, `echo two` prints both lines and the command
is reported as completed. The same applies to a remote command with `--shell` or `ssh_shell` set to fish.
Setting `local_shell: /bin/sh`, or a `#!/bin/sh` line in the script, avoids it.

fish offers nothing equal to `set -e`. The options are to run a script without its own shebang under
`/bin/sh`, which breaks scripts written in fish syntax, or to say in the README that such a script has to
check its own errors.
