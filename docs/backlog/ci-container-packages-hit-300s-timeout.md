---
worth: maybe
added: 2026-12-05
---
# CI container test packages hit the 300s test timeout

Master build run https://github.com/umputun/spot/actions/runs/47166273738 (2026-12-03) failed with
`cmd/spot`, `pkg/executor` and `pkg/runner` each ending at `FAIL ... 300.0xxs`, the package test
timeout. Those three packages start SSH test containers. The cause has not been read yet; the log's
`panic: test timed out` goroutine dumps should name the blocked call. Later master runs passed.

Possibly related: `stalled-ssh-agent-hangs-handshake.md` describes an ssh handshake with no bound, though
that one needs a stalled agent. Separately, PR #397's first CI run failed when the runner's docker timed
out on a TLS handshake to lscr.io while pulling `lscr.io/linuxserver/openssh-server:latest`, which every
container test pulls on each run with no retry.
