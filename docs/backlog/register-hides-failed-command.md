---
worth: later
where: pkg/config/command.go:scriptParts
added: 2026-12-24
---
# register hides a failed command

`script: "cd /missing && V=1"` with `register: [V]` completes with exit 0. Without `register` the same command fails.
Confirmed with local runs while reviewing #409.

`scriptParts` adds an `echo setvar ...` line per registered or exported variable after the script. `set -e` doesn't stop
on a failure on the left of `&&`, so the script goes on to the `echo`, which succeeds and replaces the exit status.
A script with `export` gets the same lines.

`on_exit` inherits `register` of its command, so a failed `cd /app && ./restart` there still doesn't fail the task.

Clearing `register` for `on_exit` doesn't fix it: a one-line `on_exit` then runs without `set -e`, so `false; echo x`
stops failing. The fix belongs in `scriptParts`, and it has to keep the exit status of the script and work for a custom
shebang. A playbook with such a hidden failure starts to fail, so it needs a release note.
