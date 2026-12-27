---
worth: yes
where: pkg/config/playbook.go:UpdateTasksTargets
added: 2026-12-27
---
# a target exported in single quotes is not found

After `export thehost='h1.example.com'` in one task, `targets: ["$thehost"]` in the next one becomes
`__SQ__:h1.example.com`. The name matches no target, group or host, and the text after the colon is taken for a port, so
the task fails with `can't parse port h1.example.com`. Double quotes work.

`resp.vars` keeps the internal marker of single quotes, and `UpdateTasksTargets` uses the value as it is. The fix is to
cut the marker there. The environment of the next commands has no marker already.
