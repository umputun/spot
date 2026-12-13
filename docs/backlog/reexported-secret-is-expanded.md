---
worth: maybe
where: pkg/runner/commands.go:exports
added: 2026-12-13
---
# a secret that a script exports again is expanded in the next commands

`export ALIAS="$S"` in a script, or `register`, puts the secret into the next commands' `Environment`.
The runner writes it into the exports with `%q`, so it is no longer handled as a secret:

- `$(...)` inside the value runs as a command, and so does a backtick pair in sh, bash, dash and zsh. `$x` is
  replaced with the value of `x`, usually empty
- an unmatched backtick breaks the next command in those shells, and the error message can show a piece of the value

Reading the secret directly through `options.secrets` in each command has none of this. Escaping the value is
not a plain fix: the README documents that `env: {FOO: $(echo xxx)}` is expanded, and a script's variables
take the same path. `sqMarker` doesn't cover this: it keeps the `$` of a value exported in single quotes only where
`templater` puts the value into other text, not in the variable's own export. Surfaced reviewing the single-line quoting fix.
