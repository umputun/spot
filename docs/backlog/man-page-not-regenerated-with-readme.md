---
worth: later
where: Makefile:man
added: 2026-08-24
---
# No CI check that spot.1 is current with README

`spot.1` is generated from README by the `man` target and ships in every release archive
(`.goreleaser.yml:74`). CLAUDE.md names `make man` beside `make prep-site`, but nothing fails when a
README change is merged without it.

A CI check that regenerates the page and compares would remove the need to remember the step. It must
pin pandoc and ignore the `.TH` line, and it needs a generator that runs on the Ubuntu runner, since
the `man` target uses BSD `date` and `sed`.
