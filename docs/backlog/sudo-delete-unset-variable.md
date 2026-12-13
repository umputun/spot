---
worth: maybe
where: pkg/runner/commands.go:execCmd.deleteLocation
added: 2026-12-13
---
# sudo delete with an unknown variable removes a different path

With `sudo: true` the path goes unquoted into `rm -f`, or into `rm -rf` with `recur: true`. A variable that Spot doesn't
know stays in the text, and the remote shell replaces it with nothing if the host doesn't have it either. `$DIRR/old`,
with a typo in the name and `recur: true`, deletes `/old`. The delete without `sudo` has no shell and looks for a path
named `$DIRR/old`.

A shell that stops on an unset variable (`set -u`) would cover it. That changes behavior for a path with a variable of
the host that is not set there, which works today.
