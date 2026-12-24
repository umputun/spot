---
worth: maybe
where: pkg/config/command.go:validate
added: 2026-12-24
---
# cond is ignored on copy, sync, delete and wait without a warning

Only `Script`, `Echo`, `Line` and `SecretsFile` in `pkg/runner/commands.go` call `checkCondition`. A playbook with
`cond` on `copy`, `sync`, `delete` or `wait` loads without an error and the command always runs: `delete` with
`cond: "false"` removes the file and is reported as completed. The README says conditions work with the other four
types only. Confirmed with local runs while reviewing #407.

Two ways to fix it, not decided:

- reject `cond` on these types in `validate`, the way `register` is rejected without `script`. Playbooks that load
  today would stop loading.
- support `cond` there, which is a feature.

`on_exit` of these commands does check `cond`, at the end of the task. It was left that way on purpose for #407, because
dropping the check could turn a guarded restart into an unconditional one. Either fix has to settle that too. Both
change existing playbooks, so the fix goes in its own change with a release note.
