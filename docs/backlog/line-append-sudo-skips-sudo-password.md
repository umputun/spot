---
worth: later
where: pkg/runner/commands.go:Line
added: 2026-11-25
---
# line append with sudo never passes sudo_password to the write

With `sudo: true`, the append branch of `Line` builds `... | sudo tee -a <file>` itself and skips
`wrapWithSudo`, so `sudo_password` is never piped to `sudo -S` for the write. The two checks before it, `grep -q`
and the `tail` in `missingFinalNewline`, go through `wrapWithSudo` and get the password. The `sudo tee -a` shape
comes from #322, which came after sudo_password support (0a8cad34).

Reproduced over ssh on a host whose sudo needs a password: the append fails with "a terminal is required to
read the password" and writes nothing. The commands run without a tty, so sudo's cached credentials do not carry
over from one to the next.

Appending through `wrapWithSudo("tee -a <file>")` does not work: it adds its own `printf '<password>' | sudo -S`
in front of `tee`, so the text never reaches `tee`, and when sudo needs no password `tee` appends the password
to the file. Three other ways, all tried over ssh:

- `printf '<password>' | sudo -S -v; printf '<text>' | sudo tee -a <file>` writes the line and puts neither the
  text nor the password in sudo's arguments. It relies on cached credentials, so `timestamp_timeout=0` still
  fails. On a host where `tee` needs no password but another rule does, a wrong `sudo_password` adds a failed
  login per append.
- the same with `sudo -n tee -a <file> < /dev/null ||` in front sends no needless password, but creates a missing
  file before the real write, and logs a refusal on every host that needs the password.
- `sudo -S sh -c '...' "$0"` with the text as an argument puts the text in sudo's log, and a rule that allows
  only `tee` refuses `sh`.

A host that allows `tee` without a password works today.
