---
worth: later
where: pkg/config/command.go:scriptParts
added: 2026-12-25
---
# register and export fail in a fish script

With fish as the shell, `script: 'set REV ready'` with `register: [REV]` fails with exit status 127. `scriptParts` adds
`echo setvar REV=${REV}`, and fish can't read `${REV}`. `export` adds the same kind of line. Confirmed with local runs
with `local_shell: /usr/bin/fish`.

The fix is to write `$REV` there. The name can hold a variable or have a dot in it, so it has to be filled in first. The
lines are the ones in `register-returns-env-value.md`, so do both in one change. A fish script also doesn't get the line
that keeps the failure of its last command, as fish can't read `$?`. It needs one with `$status`.
