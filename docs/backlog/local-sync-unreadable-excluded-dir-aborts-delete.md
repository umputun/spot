---
worth: later
where: pkg/executor/local.go:removeExtraDstFiles
added: 2026-12-03
---
# local sync delete aborts on an unreadable excluded directory

On a local run, `sync` with `delete: true` fails with "permission denied" when the destination holds a
directory the spot user cannot read, even when that directory matches `exclude` (for example another uid's
0700 data volume). `filepath.Walk` reads a directory before calling the walk function, and the walk
function returns the read error before any exclusion check runs. SSH sync does not fail here:
`Remote.getRemoteFilesProperties` skips excluded entries before `ReadDir`, and logs and continues on an
unreadable non-excluded directory. The failure is loud and deletes nothing, because paths are collected
before any removal.

Surfaced reviewing PR #393, which passes `exclude` into this walk but leaves the error branch as it was.

Fix: in the walk function's error branch, when `info != nil && info.IsDir()` and the path is excluded,
return `filepath.SkipDir` (the `filepath.Rel` call has to move above the error check), or switch the
destination walk to `filepath.WalkDir` so the callback can skip before the read.
`TestLocal_removeExtraDstFiles_InvalidDstPath` must still fail, since there the root is missing and `info`
is nil.
