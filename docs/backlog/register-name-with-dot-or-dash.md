---
worth: maybe
where: pkg/config/command.go:setvarLine
added: 2026-12-27
---
# a registered name with a dot or a dash fails or gets a wrong value

The README example `register: ["VAR_{SPOT_REMOTE_ADDR}"]` becomes `VAR_192.168.1.10`. `setvarLine` adds
`echo setvar VAR_192.168.1.10=${VAR_192.168.1.10}` to the script, and bash and dash stop with `bad substitution`. With
`HOST_{SPOT_REMOTE_NAME}` on a host named `web-1` the line has `${HOST_web-1}`, which the shell reads as `HOST_web` with the
default `1`, so the variable gets the value `1` and the task completes.

It works only if the script prints the `setvar` line itself and exits before the added one. No shell can hold a variable
with such a name, so the example can't work as it is written.

To decide: fail with a clear message, or turn the other characters into `_`. Both need the README example changed.
