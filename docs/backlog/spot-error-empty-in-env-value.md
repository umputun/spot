---
worth: maybe
where: pkg/runner/commands.go:expand
added: 2026-12-13
---
# SPOT_ERROR is always empty in an env value

With `env: {MSG: "failed: {SPOT_ERROR}"}` and `on_error: "echo '$MSG'"`, the hook prints `failed: ` with no error text. The
same `{SPOT_ERROR}` written in `on_error` itself works. The README describes the variable for `on_error` only and doesn't
say that it can't be used through `env`.

`expand` uses an empty text for it inside a value on purpose, to keep what users get today. Filling it in would put the
error text into the environment of the hook as well, so the text has to stay safe for the shell there too.
