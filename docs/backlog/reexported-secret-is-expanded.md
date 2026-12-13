---
worth: maybe
where: pkg/config/command.go:genEnv
added: 2026-12-13
---
# a secret that a script exports again is expanded in the next commands

`export ALIAS="$S"` in a script, or `register`, puts the secret into the next commands' `Environment`.
`genEnv` writes it with `%q` and the templater runs over it, so it is no longer handled as a secret:

- `$(...)` inside the value runs as a command, and so does a backtick pair in sh, bash, dash and zsh. `$x` is
  replaced with the value of `x`, usually empty
- `{SPOT_TASK}` and other template text is replaced, and the changed value is not masked in `-v` and `--dbg`
- an unmatched backtick breaks the next command in those shells, and the error message can show a piece of the value

Reading the secret directly through `options.secrets` in each command has none of this. Escaping the value is
not a plain fix: the README documents that `env: {FOO: $(echo xxx)}` is expanded, and a script's variables
take the same path. `sqMarker` doesn't cover this: it keeps the `$` of a value exported in single quotes only where
`templater.apply` puts the value into the text, not in the export `genEnv` writes. Surfaced reviewing the single-line quoting fix.
