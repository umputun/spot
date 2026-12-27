---
worth: maybe
where: pkg/config/command.go:SetCaptured
added: 2026-12-26
---
# a variable registered or exported twice keeps its first value

If one command sets `V=old` with `register: [V]` and a later one sets `V=new` with `register: [V]`, the next command gets
`old`. `export` does the same. Nothing fails. Confirmed with local runs.

Two places keep the old value. After the first command `V` is in the environment of the second one, so its line
`echo setvar V=${V}` is filled in with `old`, as in `register-returns-env-value.md`. And `SetCaptured` ignores a name that
is set already. That rule protects a value from `env`, and the first captured value gets the same protection. Fixing
`register-returns-env-value.md` alone doesn't fix this.

To decide: should a later value replace a captured one. `Captured` already tells it from an `env` value, which has to win
as before. A playbook that depends on the first value changes, so it needs a release note.
