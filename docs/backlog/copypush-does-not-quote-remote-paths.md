---
worth: later
where: pkg/runner/commands.go copyPush
added: 2026-09-04
---
# copyPush interpolates remote paths into shell commands unquoted

Shell commands in `copyPush` take the destination straight from the playbook with no quoting:
in the sudo arm the `dst` of `mv -f`, the glob branch's `mkdir -p` and the `dst` argument it passes to
`sh -c`, and `mkdir -p` on `filepath.Dir(dst)`. A `dst` containing a space splits into two words. In a
probe with one space, a single file failed with a usage error from `mv`, and a glob with several matches
reported success with the files in another place. Other paths can do worse: when the last word is an existing
directory, `mv` takes the words before it as files to move. Without sudo the path goes over SFTP and works.

Quoting changes playbooks that work today: the shell expands `~/app`, `$HOME/app` and a glob in an unquoted
`dst`, and none of them would expand in quotes. Which of those stay supported is the open decision.

This is a usability defect rather than an injection hole in normal use: the paths come from the
operator's own playbook, and an operator who can write the playbook can already run arbitrary
commands through `script`. It still means spot cannot write to a path with a space, which is
ordinary on macOS targets.

`shellquote.Single` in `internal/shellquote` is the escaping this needs, and it holds under fish too.

Surfaced during the review of #349, whose new `template` command quotes its own remote paths and
so reads as if the shared copy path does too.
