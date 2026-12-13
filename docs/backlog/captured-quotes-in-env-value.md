---
worth: maybe
where: pkg/runner/commands.go:templater.exports
added: 2026-12-13
---
# double quotes in captured text are lost in another variable's export

With `say "hi"` captured in `CAP`, `env: {F: "pre-$CAP"}` becomes `export F="pre-say "hi""`, so `printenv F` prints
`pre-say hi`. An odd number of quotes is a syntax error, and the command fails.

Escaping the quotes is not the fix: in `env: {BODY: "$(printf '%s' '$CAP')"}` the inner single quotes keep the added
backslashes, and valid JSON comes out broken. A fix has to know the quotes around the place the value goes to.
