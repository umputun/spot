---
worth: later
where: pkg/runner/commands.go:copyPush
added: 2026-12-13
---
# sudo copy with mkdir takes the parent directory with filepath.Dir

With `sudo` and `mkdir: true`, `copyPush` builds `mkdir -p` from `filepath.Dir(dst)`, while `dst` is shell text:

- a quoted `dst` such as `"/srv/my dir/file"` is cut inside the quotes, the shell refuses the command and the copy
  fails after the upload. The escaped form, `/srv/my\ dir/file`, works.
- `..` is resolved before symlinks are followed, so with `cur -> rel/v1` a `dst` of `cur/../bin/x` creates `bin` in
  another place than the file goes to. `sftpUpload` cuts at the last separator for this reason (PR #401).

Cutting at the last `/` fixes only the second one. `mkdir -p "$(dirname <dst>)"` fixes the first, but a `dst` with a
final `/` then loses the directory itself, and it has to be tried in fish 3.x. When `src` matches several
files, the extra `mkdir` is not needed, since `mkdir -p <dst>` runs anyway.
