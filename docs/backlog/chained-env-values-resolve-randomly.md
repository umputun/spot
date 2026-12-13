---
worth: yes
where: pkg/runner/commands.go:apply
added: 2026-12-13
---
# an env value that refers to another one resolves differently from run to run

`templater.apply` ranges over the `env` map, and Go randomizes that order. The README documents
`env: {BAR: yyy, FOO: xxx$BAR}` as `FOO` being `xxxyyy`. That holds when `FOO` is visited before `BAR`; otherwise
`$BAR` stays in the text. `echo '$FOO'` printed `xxx$BAR` in 17 of 24 runs and `xxxyyy` in 7. The same happens in script
files, and with `xxx{BAR}` in double quotes. `echo "$FOO"` with `xxx$BAR` is always right, as the shell expands what is
left.

The fix needs a rule first. A sorted order makes the result stable but wrong for half of the names, and repeating the
pass never ends for a value that refers to itself, such as `PATH: "$PATH:/opt/bin"`. Found by revmux on the single-line
quoting fix, and reproduced with and without it. The exports and the body are filled in separately, so one command can
get both results.
