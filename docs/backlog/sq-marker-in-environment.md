---
worth: later
where: pkg/runner/commands.go:exports
added: 2026-12-13
---
# a variable exported in single quotes reaches the next commands' environment with the marker

After `export OUT='plain'` in one command, `printenv OUT` in the next one prints `__SQ__:plain`. With `export OUT='p$X'` it
prints `__SQ__:p`, as the shell also expands `$X`, unset here. `echo $OUT` is right, because `templater` puts the value into the text
and handles the marker there. So only programs that read the variable from the environment get the wrong value. An `env`
value that refers to `OUT` is right too.

The fix is small: `exports` has to cut the marker and write `$` as `\$`, as it does for a value inside another one. It was
left out of the change that made `env` references stable, as a separate change of behavior.
