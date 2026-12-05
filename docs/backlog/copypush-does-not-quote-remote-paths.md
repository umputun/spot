---
worth: later
where: pkg/runner/commands.go copyPush
added: 2026-09-04
---
# copyPush interpolates remote paths into shell commands unquoted

Shell commands in `copyPush` take the destination straight from the playbook with no quoting:
`chmod +x %s` in the non-sudo arm, and in the sudo arm `mv -f %s %s` (its source is unquoted too
when it is the temp path built from the base name of `dst`), the glob branch's `mkdir -p` and the
`dst` argument it passes to `sh -c`, and `mkdir -p` on `filepath.Dir(dst)`. A `dst` containing a
space splits into two words, so `mv` reports a usage error and the copy fails after the file has
already been staged in the remote temp directory, leaving it behind.

This is a usability defect rather than an injection hole in normal use: the paths come from the
operator's own playbook, and an operator who can write the playbook can already run arbitrary
commands through `script`. It still means spot cannot write to a path with a space, which is
ordinary on macOS targets.

`singleQuoted` in `pkg/runner/commands.go` (#380) is the escaping this needs: `'` becomes `'\''` and
`\` becomes `'\\'`, which holds under fish too. `wrapWithSudo` still escapes the sudo password
inline without the backslash case (sudo-password-escaping-breaks-under-fish.md); use the helper
at every call site.

Surfaced during the review of #349, whose new `template` command quotes its own remote paths and
so reads as if the shared copy path does too.
