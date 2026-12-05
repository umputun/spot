---
worth: later
where: pkg/runner/commands.go:copyPush
added: 2026-12-05
---
# sudo glob copy to ./ or / breaks on the staging path

The sudo arm stages several glob matches under `tmpRemoteDir + "/" + filepath.Base(dst)`. With dst `./`
that is `<tmp>/.`: the files move into dst, then `rmdir '<tmp>/.'` fails, so the task reports failure
after the copy succeeded. With dst `/` it is `<tmp>//`, which ends in `/`, so the per-file `find ... mv`
branch is skipped and the plain `mv -f <tmp>// /` moves the whole staging directory instead of its files.

Staging the matches under a fixed subdirectory name, not one derived from dst, would avoid both. Surfaced by the
revmux round on the sudo single-file fix (#402).
