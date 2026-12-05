---
worth: later
where: pkg/executor/remote.go:sftpUpload
added: 2026-12-05
---
# a remote upload canceled mid-copy leaves the destination truncated or partly written

`sftpUpload` writes the destination in place: `sftpClient.Create` truncates it, then `io.Copy`
streams into it. A cancel (Ctrl-C, a task timeout) after `Create` closes the session and returns
`context canceled`, but the remote file is already empty or holds only the bytes copied so far.
A config pushed over a working one is left broken on the host. `sftpDownload` avoids this by
copying into a temp file beside the destination and renaming it only after a successful copy.

The cancel-before-open case (a cancel that lands before `Create`) is fixed: both `Remote.Upload`
and `sftpUpload` check `ctx.Err()` before touching the destination. What is left is a cancel or
error during the copy itself.

The fix is upload-side temp-and-rename: write to a sibling temp file, then `PosixRename` over the
destination. The mode is not the problem, since `sftpUpload` already sets the source's mode on the
destination. Replacing the entry instead of writing into it is: a file owned by another user gets
the uploader as owner, a destination symlink is replaced rather than written through, hard links
break, and the upload needs write permission on the directory rather than only on the file. It
also has to fit the sudo staging path, which is why it is a change of its own. The same rewrite can close the mode window in
`sftp-upload-widens-mode-before-narrowing-it.md`, by creating the temp file 0600 and setting the
final mode before the rename. Surfaced by revmux reviewing the directory-source fix on branch
`forced-local-self-copy`.
