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
also has to fit the sudo staging path, which is why it is a change of its own. The same rewrite would
close most of what is left of the mode window. An existing 0644 file overwritten from a 0600 source stays readable
by others until the copy ends. A new file is created with the server's default mode and narrowed to 0600 before
the first write, so a reader that opens it between the two still sees what is written later. A temp file created
0600, with the final mode set before the rename, covers the first case; the second needs the mode sent with
the open request. Surfaced by revmux reviewing the directory-source fix on branch
`forced-local-self-copy`.
