---
worth: later
where: pkg/config/command.go:scriptCommand
added: 2026-11-19
---
# a single quote in a single-line command breaks its sh -c '...' wrapper

`scriptCommand` wraps every single-line command as `<shell> -c '<body>'` and escapes no `'` inside
it. Remotely the login shell parses the wrapper first, so `echo 'a  b'` prints `a` (the quotes end
the wrapper and the rest becomes `$0`), `echo "it's"` fails with `unexpected EOF`, `awk '{print $2}'`
loses its program, and a secret or `env:` value with an apostrophe either drops its quotes or breaks the
command. Script files are not affected. A local run is affected when `$SHELL` is not the shell in the
wrapper; when it is, or when the wrapper is a literal `sh -c`, `Local.Run` strips the wrapper and the body runs
intact. With sudo the command starts with `sudo` or `printf`, so nothing is stripped and a local run is affected
too. `Echo` with sudo builds the same wrapper on its own.

Design:

- escape after templating, because `prepScript` substitutes `env:` values into the wrapped string
  afterwards and a template value can bring its own `'` (the same step that rewrites secret values, see
  templater-rewrites-secret-values.md, so do both together); keep `GetScript`/`GetWait`/`GetCondition`
  as they are and give the runner an additive way to render the body after templating, then wrap
  it with `shellquote.Single`
- leave the sudo copy path and uploaded scripts outside the new wrapping (`commands.go` copy
  passes raw multi-line move text)
- `Local.Run` strips the wrapper by trimming one quote at each end, blind to the body, so an escaped `'\''`
  comes out unbalanced. It has to decode the generated wrapper exactly, or stop stripping it
- `AllSecretValues` needs one more spelling, `shellquote.Single` over the double-quoted form that
  `getSecrets` writes, and its `%q` form, or a secret that both forms change, such as `pa's$word`, would
  show in the completion details and the echo
- test the same bodies through the remote-shaped wrapper and `Local.Run`

Behavior change: valid inner shell syntax survives the outer wrapper after templating, so quoted
single-line remote commands stop being mangled. A playbook that relies on the current mangling changes
output: a hand-written `'"'"'`, or `echo '$HOME'`, which prints the home directory today and would print
`$HOME`. A changed exit status can also flip a `cond` or end a `wait`.
