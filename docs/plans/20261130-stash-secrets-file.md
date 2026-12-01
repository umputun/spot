# Stash secrets provider, secrets_file command and SSH host key check

## Overview
- `secrets_file` installs a compose env file on a host from values held by a secrets provider. Delivery never puts the values into argv, the environment of a command, temp scripts or logs, and the file on the host is never readable by others, not even while it is written. Compose then loads the file into the container's environment, as it does with any env file.
- A stash (github.com/umputun/stash) provider joins spot, vault, aws and ansible-vault behind the same `SecretsProvider` interface.
- `--known-hosts` makes spot verify SSH host keys. Runs that do not set it behave as today.

## Context (from discovery)
- files: `pkg/executor/connector.go`, `pkg/executor/remote.go`, `pkg/secrets/`, `pkg/config/command.go`, `pkg/config/playbook.go`, `pkg/runner/runner.go`, `pkg/runner/commands.go`, `cmd/spot/main.go`, `schemas/playbook.json`, `README.md`, `site/docs/llms.txt`
- patterns: commands are `execCmd` methods dispatched in `Process.execCommand`; failures go through `errorFmt`, otherwise `on_error` cannot unwrap them; transfers follow `sftpUpload` (own ssh session, `sftpCancelGrace` on cancel); provider flags are nested groups in `SecretsProvider` of `cmd/spot/main.go`
- task-level `options.local` and `options.sudo` are merged into commands in `config.New` after `checkConfig`, so a check on them belongs after that merge
- dependencies: `golang.org/x/crypto/ssh/knownhosts` (same module, newly vendored), `github.com/go-pkgz/repeater/v2` v2.3.0 (new, approved)
- probe evidence: compose-go v2.0.0 to v2.17.0 round-trip the encoder below; a server with ed25519 and ecdsa keys is rejected by the stock known_hosts callback when only ed25519 is recorded

## Development Approach
- **testing approach**: Regular (code first, then tests, in the same task)
- complete each task fully before moving to the next; all tests pass before the next task starts
- every task includes new or updated tests, success and error cases, in the existing test file of the source file
- update this plan when scope changes during implementation
- existing providers and existing commands keep their behavior; nothing in `loadSecrets` or `getSecrets` changes

## Code-Quality Rules (HARD — verify against every task before marking complete)

These rules supplement project CLAUDE.md and are NOT optional. They are the gate for marking any task complete. If a rule is violated, the task is not done — refactor, re-test, then mark complete.

**Signatures (hard limits):**
- No function or method has 4+ parameters. `ctx context.Context` does not count toward the budget. If you need 4+, use an option struct (e.g., `type fooOpts struct { ... }`).
- No function or method has 4+ return values. Split the function into two single-purpose ones, or return a struct.
- Multiple adjacent same-type parameters (`oldLine, newLine int`) are a swap hazard — review whether they belong on a struct.

**Methods vs standalone helpers (project rule, hard):**
- If a function is called only from methods of a single struct, it MUST be a method on that struct. Calling pattern decides, not field access.
- Standalone helpers are reserved for: (a) constructors and entry points (`Parse...`, `New...`, `Decorate...`), (b) utilities shared by multiple unrelated types or by both standalone functions AND methods, (c) tiny cross-cutting helpers.
- Before adding any standalone helper, mentally walk its callers. If every caller is a method of one type, make the helper a method on that type.

**Visibility (private by default, hard):**
- Lowercase identifiers by default. Only export when an out-of-package caller exists.
- Exception (per CLAUDE.md): methods called by other structs in the same package CAN be exported for inter-component API clarity. This is the only exception. It does not extend to types, functions, constants, or variables.
- Before exporting any new identifier, grep for cross-package callers. If none, lowercase it.

**Comments (default: none, hard):**
- Default to writing no comments. Add one only when the WHY is non-obvious (a hidden invariant, a workaround, behavior that would surprise a reader).
- Exported items get godoc comments starting with the name. Unexported items get lowercase non-godoc comments — or no comment at all.
- Never describe WHAT the code does when the code itself is self-evident. Never write multi-paragraph comments on routine helpers.

**Per-task gate (before marking ANY checkbox complete):**
1. Formatter runs clean (`~/.claude/format.sh` or `gofmt -s -w` + `goimports -w`).
2. `golangci-lint run --max-issues-per-linter=0 --max-same-issues=0` reports zero issues.
3. `go test ./... -race` passes.
4. Scan the new code for the four rule classes above. Specifically:
   - Grep new function signatures: `grep -nE '^func.*\(.*,.*,.*,.*\)' app/<path>/*.go` — any hit with 4+ comma-separated params (excluding `ctx`) is a violation. Same for the return-value side.
   - For every new standalone helper, `grep -rn 'helperName(' --include='*.go'` and confirm at least one caller is NOT a method of a single type. If all callers are methods of one type, convert.
   - For every new exported identifier, grep cross-package. If no out-of-package hit, lowercase it.
5. Only after 1–4 pass: mark the task complete.

If a previous task shipped a violation (spotted later by user, reviewer, or yourself): fix it in the next commit BEFORE starting the next task. Do not let violations accumulate.

**Project exceptions and additions:**
- the linter runs as `golangci-lint run --max-issues-per-linter=0 --max-same-issues=0` from the worktree top level, then `unfuck-ai-comments run --fmt --skip=mocks ./...`
- one test file per source file, mocks by moq only
- the gate above names `app/`; the paths here are `pkg/` and `cmd/`
- `HostVerified` (task 1) and `WritePrivateFile` (task 3) get their production caller in task 4; the export gate accepts them until then

## Testing Strategy
- **unit tests**: required in every task. The provider is tested against `httptest.NewTLSServer`, host key selection against an in-process ssh server, the dotenv encoder with a table of awkward values.
- **container tests**: `WritePrivateFile` and the `secrets_file` end-to-end case run against the existing `startTestContainer` openssh server.
- no UI e2e tests in this project

## Progress Tracking
- mark completed items with `[x]` immediately when done
- add newly discovered tasks with ➕ prefix, blockers with ⚠️ prefix

## Decisions carried from the draft

The draft is the handoff plus the design page of 2026-11-30.

| Decision | State | Reason when changed, added or dropped |
|---|---|---|
| stash provider on net/http, bearer token, https, single URL | kept | |
| retry transient failures within a total deadline, 401/403/404 at once | kept | repeater/v2, 1 minute per key |
| new command outside `options.secrets`, lazy, no reads on dry run | kept | |
| map of env name to key plus optional field | changed | a list of `{name, key, field}`, since `#` is legal in stash keys and a list needs no custom unmarshalling |
| missing or empty value fails before install | kept | the stash provider also fails on `$ZK$` values |
| the guarantee covers one command on one host: no fleet rollback, earlier steps may have run | kept | |
| the install precedes stop and recreate | kept | documented, with the skip and `on_exit` cases |
| values and response bodies never in stash errors or debug output | kept | errors of the other providers are printed as today, since hiding them would lose the reason of the failure |
| compose dotenv rendered in memory | kept | double quotes with three escapes |
| private staging dir 0700 on the target filesystem, rename at 0600 | kept | |
| same bytes for every replica in a run | kept | memoized by key for the spot run |
| provider declares that it needs verified hosts | changed | general `--known-hosts`, required by stash; one mechanism other providers can use |
| verification for every connection of a strict run | kept | done in the connector |
| `options.secrets` works with stash | kept | rejecting it was considered and dropped |
| `secrets_file` requires verified hosts with every provider | added | the file would otherwise go to an unchecked host |
| sudo and local for `secrets_file` | dropped | SFTP only in this version |
| `dst` with template variables, as in `copy` | dropped | literal and absolute, checked on load; env carries remote output |
| path-like keys under `options.secrets` | deferred | `docs/backlog/script-file-exports-invalid-secret-names.md`, a change of its own for every provider |
| `runner.Playbook` gains a method | added | the interface has grown this way before (`TasksByTag`, `UpdateRegisteredVars`) |
| skip an unchanged file | dropped | compose hashes content, not mtime |
| `@cert-authority` known_hosts entries | dropped | pinned raw keys only |

## Solution Overview
- the connector owns host key verification and marks the `Remote` it returns, so the check in `secrets_file` follows the connection
- the provider interface stays `Get(key) (string, error)`; `PlayBook.Secret` reads through it on demand, once per key per spot run, errors included
- rendering lives in `pkg/config` and has no side effects besides the reads it asks for; installing is an SFTP-only method on `executor.Remote`, so no shell sees the values or the path
- `executor.Interface` is not widened; the runner uses a small consumer-side interface for the two methods it needs

**Security.** Untrusted input: the stash response, the identity of the host, values from the provider. Bounds: TLS, no redirects, response size and time limits, known_hosts, dotenv escaping. New power: a playbook can deliver any key the token can read to any path the ssh user can write; read-only prefix grants on the token and a reviewed playbook bound it. Left open and documented: values from `secrets_file` are not masked if a later script prints the file, and local scripts inherit the token from spot's environment.

## Technical Details

Playbook:

```yaml
- name: install secrets
  secrets_file:
    dst: /srv/app/deploy.env
    vars:
      - {name: DB_PASSWORD, key: app/secrets/db}
      - {name: AWS_ACCESS_KEY_ID, key: app/secrets/aws, field: id}
      - {name: AWS_SECRET_ACCESS_KEY, key: app/secrets/aws, field: secret}
```

Order in `execCmd.SecretsFile`: dry run reports and returns; host not verified or local run fails; `cond`; read and render; write. Keys and `dst` are literal and never templated, since env carries remote output. `resp.details` shows the number of variables and `dst` only.

Encoder: `NAME="` + `strings.NewReplacer("\\", "\\\\", "\"", "\\\"", "$", "\\$")` + `"` + newline, in list order.

Field: the value must be a JSON object and the field a non-empty string. The JSON error is never wrapped, as it can quote the value.

Flags: `--known-hosts` / `SPOT_KNOWN_HOSTS`; `--secrets.provider=stash`; `--secrets.stash.url` / `SPOT_SECRETS_STASH_URL`; `--secrets.stash.token` / `SPOT_SECRETS_STASH_TOKEN`.

Stash limits, constants: 1 minute per key in total, 10 seconds per attempt, 1 second between attempts, 1 MiB per response. Retried: transport errors except a failed certificate check, 502, 503, 504. The attempt count (120) is above what fits in a minute, so the deadline ends the retries. `CheckRedirect` returns `http.ErrUseLastResponse`, so a 3xx is a non-200 status. Everything else fails at once.

## What Goes Where
- **Implementation Steps**: code, tests and documentation in this repository
- **Post-Completion**: checks on the work hosts

## Implementation Steps

### Task 1: Verify SSH host keys against known_hosts

**Files:**
- Modify: `pkg/executor/connector.go`
- Modify: `pkg/executor/connector_test.go`
- Modify: `pkg/executor/remote.go`
- Modify: `pkg/executor/remote_test.go`
- Modify: `cmd/spot/main.go`
- Modify: `cmd/spot/main_test.go`
- Modify: `vendor/`

**Design Contract:**

Type: none new

Methods (full signatures):
- `(c *Connector) WithKnownHosts(file string) (*Connector, error)`
- `(c *Connector) hostKeyAlgorithms(host string, remote net.Addr) []string`
- `(ex *Remote) HostVerified() bool`

Standalone helpers planned: none

Exports: `WithKnownHosts` (called by `makeRunner` in `cmd/spot`), `HostVerified` (called by `pkg/runner`)

- [x] `WithKnownHosts` loads the file into `Connector.hostKeyCallback`; `sshConfig` is unchanged and `sshClient` sets `HostKeyCallback` and `HostKeyAlgorithms` on the config it returns, where `host` and `conn.RemoteAddr()` are in scope; without the option the connector accepts any key as today
- [x] offered host key algorithms come from the recorded keys of the dialed `host:port` (`KeyError.Want` of a throwaway key), deduplicated, with `ssh-rsa` expanded to `rsa-sha2-512` and `rsa-sha2-256`
- [x] `Remote.hostVerified` carries whether its connection was verified
- [x] `--known-hosts` flag with `SPOT_KNOWN_HOSTS`, `~` expanded, an unreadable file or an empty value (an unset shell variable) fails before any connection, only an absent option turns the check off; not loaded with `--local`, which makes none
- [x] vendor only adds `ssh/knownhosts`; `go.mod` is unchanged by this task
- [x] tests: known host, unknown host, changed key, two key types with one recorded, RSA key recorded (`ssh-rsa` expansion), no option set, hashed entry, non-standard port, missing file, file with malformed lines only (fails on load), empty file (loads, every host is unknown), `~` expansion, empty and absent values from the flag and the environment, `--local` with a missing file, `HostVerified` on and off
- [x] run tests - must pass before task 2

### Task 2: Add the stash secrets provider

**Files:**
- Create: `pkg/secrets/stash.go`
- Create: `pkg/secrets/stash_test.go`
- Modify: `cmd/spot/main.go`
- Modify: `cmd/spot/main_test.go`
- Modify: `go.mod`, `go.sum`, `vendor/`

**Design Contract:**

Type:
- `StashProvider{baseURL, token string; client *http.Client}` (exported: built by `makePlaybook` in `cmd/spot`; fields private)
- `stashStatusError{code int}` (private: lets `retryable` tell 502, 503 and 504 from the other statuses)

Methods (full signatures):
- `(p *StashProvider) Get(key string) (string, error)`
- `(p *StashProvider) fetch(ctx context.Context, location string) (string, error)` - one attempt
- `(p *StashProvider) location(key string) (string, error)` - checks the key and builds the URL
- `(p *StashProvider) retryable(err error) bool` - the repeater's error classifier
- `(e stashStatusError) Error() string`

Standalone helpers planned:
- `NewStashProvider(baseURL, token string) (*StashProvider, error)` - constructor

Exports: `StashProvider`, `NewStashProvider` (both used by `cmd/spot`), `Get` (`config.SecretsProvider`)

- [x] constructor requires an https URL with an optional path only (no credentials, query or fragment, since the key is appended to it) and a token; the client does not follow redirects
- [x] `location` escapes each segment and refuses an empty key, empty, `.` and `..` segments, and keys whose first segment is `history` or `subscribe`, which are other stash routes
- [x] `Get` retries within the limits above; every request inherits the total deadline, and when it ends, `Do` returns the context error, so the last failure comes from `Stats().LastError`
- [x] an oversized response, a `$ZK$` value and any non-200 status fail; errors carry the key and the status, never the body or the token
- [x] provider flags, and the run refuses to start with the stash provider and no `--known-hosts`, except with `--local`, before the playbook loads
- [x] `go.mod` gains only `repeater/v2`; each `Get` makes its own `Repeater`, which is not safe for concurrent use
- [x] tests: value, 401, 403, 404, 400, 500 without retry, 503 then success, transport error then success, deadline exhausted during a request and during the wait between requests, failed certificate check without retry, redirect without retry and with no location in the error, oversized body, `$ZK$`, bad keys, `history-service/db` accepted, `http` URL, empty token, no body or token in any error, startup refusal and its `--local` exemption; TLS tests replace only `client.Transport`, so the redirect refusal stays under test, and the deadline test uses `testing/synctest` with an in-memory `RoundTripper`
- [x] run tests - must pass before task 3

### Task 3: Write a private file over SFTP

**Files:**
- Modify: `pkg/executor/remote.go`
- Modify: `pkg/executor/remote_test.go`, `pkg/executor/connector_test.go` (shared ssh test server)

**Design Contract:**

Type: none new

Methods (full signatures):
- `(ex *Remote) WritePrivateFile(ctx context.Context, remote string, content []byte) error`
- `(ex *Remote) installPrivateFile(ctx context.Context, client *sftp.Client, remote string, content []byte) error` - stage, rename, clean up

Standalone helpers planned: none

Exports: `WritePrivateFile` (called by `pkg/runner`)

- [x] staging is `.spot-<random>` next to the target: mkdir, chmod 0700, create with `O_EXCL`, chmod 0600, write, close, `PosixRename`, remove the directory
- [x] a failure before the rename leaves the installed file as it was; there is no delete-then-rename fallback
- [x] the whole operation runs in one goroutine that checks `ctx` between steps and right before the rename, and removes its staging over the same session
- [x] on cancel the caller waits for it up to `sftpCancelGrace`, then closes the session and returns; cleanup is best effort, and a lost connection may leave the private staging directory, or leave the result of the rename unknown; the bound covers an established SFTP session on a responsive SSH transport, the same as `sftpUpload`, while session setup and `session.Close` on a stuck transport stay unbounded
- [x] paths use `path`, not `filepath`
- [x] tests in the container: new file, replaced file with other mode and content, 0600 result, no staging left, missing directory, directory not writable, target is a directory, canceled before the write
- [x] tests against an in-process ssh server with `sftp.NewRequestServer` and a blocking handler that implements `PosixRename` itself, since the request server falls back to `Rename` otherwise: staging is 0700 and the file 0600 before the first write, a failed rename keeps the old file and is not followed by a remove of it, canceled during the write and before the rename leaves the old file intact and no staging, a stuck server returns after the grace
- [x] run tests - must pass before task 4

### Task 4: Add the secrets_file command

**Files:**
- Create: `pkg/config/secrets_file.go` (the new types, `Render`, the encoder, `lazySecrets`)
- Create: `pkg/config/secrets_file_test.go`
- Modify: `pkg/config/command.go`
- Modify: `pkg/config/command_test.go`
- Modify: `pkg/config/playbook.go`
- Modify: `pkg/config/playbook_test.go`
- Modify: `pkg/runner/runner.go`
- Modify: `pkg/runner/runner_test.go`
- Modify: `pkg/runner/commands.go`
- Modify: `pkg/runner/commands_test.go`
- Modify: `pkg/runner/mocks/playbook.go` (generated)
- Create: `pkg/runner/mocks/private_writer.go` (generated)
- Modify: `cmd/spot/main_test.go`
- Modify: `schemas/playbook.json`
- Modify: `README.md`, `site/docs-src/index.md` (by `make prep-site`), `site/docs/llms.txt`, `CLAUDE.md`

**Design Contract:**

Types:
- `SecretsFileInternal{Dest string; Vars []SecretsFileVar}` (exported like the other command types, read by `pkg/runner`)
- `SecretsFileVar{Name, Key, Field string}` (exported: runner tests build `config.Cmd` literals with it, as with the sibling command types)
- `lazySecrets` (private to `pkg/config`; held by pointer, since playbook tests copy `PlayBook` by value)
- `privateWriter` (private interface in `pkg/runner`: `HostVerified() bool`, `WritePrivateFile(ctx context.Context, remote string, content []byte) error`), mocked with `//go:generate moq -out mocks/private_writer.go -pkg mocks -skip-ensure -fmt goimports . privateWriter:PrivateWriterMock`

Fields on existing types:
- `Cmd.SecretsFile *SecretsFileInternal`, a pointer so that an empty block is told from an absent one (`Cmd.UnmarshalYAML` sets an empty value for a bare `secrets_file:`, which decodes to nil), tags `yaml:"secrets_file" toml:"secrets_file"`; tags on the new types are `dst`, `vars`, `name`, `key`, `field`, both formats
- `PlayBook.lazySecrets *lazySecrets`, set in the first literal of `config.New`, ahead of its early ad-hoc returns
- `execCmd.dry bool`, `execCmd.secret func(key string) (string, error)`, `execCmd.writer privateWriter`, set in `runTaskOnHost`; `writer` is assigned from the `*executor.Remote` that `Connect` returns, inside that branch, so it stays a nil interface without a connection
- `runner.Playbook` gains `Secret(key string) (string, error)`

Methods (full signatures):
- `(s SecretsFileInternal) Render(get func(key string) (string, error)) ([]byte, error)`
- `(s SecretsFileInternal) value(v SecretsFileVar, get func(key string) (string, error)) (string, error)`
- `(cmd *Cmd) validateSecretsFile() error`
- `(l *lazySecrets) get(key string) (string, error)`
- `(p *PlayBook) Secret(key string) (string, error)`
- `(p *PlayBook) checkSecretsFiles() error`
- `(ec *execCmd) SecretsFile(ctx context.Context) (resp execCmdResp, err error)`

Standalone helpers planned: none

Exports: `SecretsFileInternal`, `Render`, `Secret` (used by `pkg/runner`), `SecretsFileVar` (see above); `execCmd.SecretsFile` follows the other command methods

- [x] `secrets_file` parses in YAML and TOML; `validate` rejects it beside another command even when incomplete, an empty block included (bare `secrets_file:`, `secrets_file: {}`, an empty TOML table), and requires `dst` to be absolute, equal to its `path.Clean` form and without `$`, `{` and `}`, so a template variable is refused on load, at least one var, unique shell-style names and a key for each
- [x] `local` and `sudo` on `secrets_file`, inherited from the task included, fail the playbook load after the options merge and before secrets load
- [x] `lazySecrets` keeps one `sync.OnceValues` per key under a mutex that is not held during the read; `options.secrets` loading does not use it; `PlayBook.Secret` returns an error with no provider and on a `PlayBook` built without `config.New`
- [x] `Render` follows the encoder and field rules above and fails on an empty value, naming the variable and key only
- [x] `SecretsFile` follows the order above, failures use `errorFmt`, and the read closure returns `ctx.Err()` before each key, so a cancel stops between keys
- [x] schema gets `secretsFileSpec`, the `secrets_file` command property and its `oneOf` entry
- [x] tests: parsing and validation tables with the three empty-block forms, inherited local and sudo, empty value, `Secret` on a `PlayBook` built without `config.New`, one read per key across hosts and tasks with errors cached, encoder table, field cases with no value in the error, dry run without reads, failed `cond` without reads, unverified host without reads, `--local` refused, provider error, no provider, cancel between two keys, `on_error` runs after a failure
- [x] container test in `cmd/spot/main_test.go`: a playbook installs the file on a verified host with mode 0600, a second run with a fresh playbook and a rotated value replaces it, a run with a missing key leaves the rotated file in place, and the values appear in no log at `-vv` and `--dbg`; the file is read back without the expected bytes in a remote command
- [x] documentation: command, provider, `--known-hosts`, the limits of `options.secrets` with stash (flat names, read at load, dry runs included, argv and temp scripts; only keys with a `secrets` segment are encrypted by stash), no masking of later output, `dst` in an existing directory only trusted users can write to, and install placed before stop or recreate, unconditional or sharing their `cond`, `only_on` and filters (a skipped install succeeds), with no `ignore_errors` and no stop or recreate in `on_exit`; a `field` needs a JSON string value, known_hosts has to hold the raw keys of the hosts, `@cert-authority` is not supported, and unparsable lines are skipped; the sentence on which commands take `cond` in README and llms.txt lists `script`, `echo`, `line` and `secrets_file`, which closes `docs/backlog/docs-say-cond-works-only-with-script-and-echo.md` (delete it); the man page stays with its backlog item; then `make prep-site`
- [x] verify every requirement in Overview and every row of the decisions table
- [x] run the full completion sequence: `gofmt`, `go generate ./...`, `unfuck-ai-comments run --fmt --skip=mocks ./...`, `golangci-lint run --max-issues-per-linter=0 --max-same-issues=0`, `go test -race ./...`; coverage of new code at 80% or more
- [ ] move this plan to `docs/plans/completed/`

## Post-Completion
*Informational, no checkboxes*

- the work pilot confirms that the target SFTP server supports `posix-rename@openssh.com`, that the ssh user can write to the env file directory, and that compose of the version in use reads the file
- callers serialize overlapping deploys of one workload
- existing limits of other providers, not changed here: an AWS secret stored as binary panics (`pkg/secrets/aws.go`), a null ansible-vault value reads as `<nil>` (`pkg/secrets/ansible_vault.go`)

Smells pre-check: 11 items fixed before save (no hard-limit violations; mock name, unpinned contract shapes, file placement, cancellation, justifications)
