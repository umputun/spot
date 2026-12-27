---
worth: yes
where: pkg/config/command.go:setvarLine
added: 2026-12-25
---
# register and export return the env value, not the one the script set

With `env: {REV: old}`, `script: 'REV=new'` and `register: [REV]`, the next command gets `old`. The same happens with
`export REV=new`. Nothing fails, so a later command runs with the wrong value. Confirmed with local runs.

`scriptParts` adds `echo setvar REV=${REV}` after the script and fills in the variables of that line, so `${REV}` becomes
the value from `env` before the shell runs. The line goes through it because a name in `register` can hold a variable, as
in `VAR_{SPOT_REMOTE_ADDR}`.

The fix is to fill in the script and the names, and leave the `${NAME}` that reads the value back to the shell, as
`setvarLine` does for a name in `Captured`. A playbook that depends on the old value changes, so it needs a release note.
Do it together with `fish-register-export-fails.md`.
