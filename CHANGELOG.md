# Changelog

## Versioning policy

`mxc-go` follows **v0.x = unstable**: breaking changes may ship in any minor
release until v1.0, after which it follows semver. Each release names the MXC
commit it was tested against.

## Unreleased

- Changed: outside Windows, `Run` and `RunJSON` return the raw output bytes with
  any context. Before, a context that could not be canceled gave lossily decoded
  text. Processes the workload left behind are given 500 ms to close its output.
- Fixed: waiting on a spawned process now runs the native wait once it has
  exited, so backend failures are reported instead of passing for the
  workload's exit, and teardown warnings are not lost.
- Fixed: `sandbox-run --net allow` in the examples runs the command instead of
  being refused.
- Fixed: `Validate` includes `ProvisionRequest.Extra`, so a dry run checks the
  document `Provision` would send.
- Fixed: the `codeinterp` example's streamed output no longer breaks a character
  that is split between two reads.
- Fixed: a negative `Workload.Timeout` is an error instead of meaning no limit.
- Fixed: `Exec` honors cancellation once the process has started.
- Fixed: when a context is what killed a process, `Wait`, `Output` and `Run`
  return that context's error, instead of sometimes returning exit code -1.
- Fixed: on macOS, waiting on a spawned process that timed out no longer fails
  now and then with `backend_error: wait failed`, and `Kill` no longer reports
  a failure for a tree that is already exiting.
- Fixed: on Seatbelt and Bubblewrap, `Workload.Timeout` now applies to a
  spawned process while nothing is waiting on it, so reading its output no
  longer outlasts a workload that runs past the deadline.
- Fixed: `Close` ends the context watcher, so runs with a long-lived context no
  longer leak a goroutine each.
- Fixed: a dropped `Process` is also reclaimed when its context can be canceled,
  and is no longer killed while one of its streams is still in use.
  A workload whose `Process` and streams are all dropped is therefore killed at
  the next collection, not when its context ends.

- Examples: `sandbox-run` CLI and `codeinterp` service with a hostile test suite and a smoke script.

- Telemetry consent flow: `TelemetryNeedsConsentPrompt` and `RequestConsent` with a
  panic-safe presenter callback.
- A finalizer reclaims a `Process` that is dropped without `Close`.
- TLA+ model of the close protocol, a typed-request property test, and
  `gofumpt`/`goimports`/`revive` formatting and import rules.

Initial implementation, tested against MXC `c6f301d` (see `MXC_REF`):

- Typed `1.0.0` request model, `Run`/`RunJSON`, `Spawn`/`SpawnJSON`, `SpawnPTY`.
- Live processes with `io.Reader`/`io.Writer` stdio, `Wait`, `Output`, `Kill`,
  `Resize`, and context cancellation.
- Persistent-container lifecycle, discovery, telemetry consent, structured errors.

Behavior worth knowing (found while hardening before the first tag):

- `Spawn`, `SpawnPTY` and `SpawnExec` bind the process to their `ctx`, like
  `exec.CommandContext`: canceling it kills the sandboxed process tree.
- `Process.Close` kills the tree first, so it cannot hang behind a blocked
  stream read or write. `Run`/`Output` close stdin and bound the drain when a
  grandchild keeps the pipes open.
- `RunJSON`/`SpawnJSON` reject a NUL byte instead of letting the C boundary
  silently truncate the request.
- Telemetry: `TelemetryConsent` and `TelemetryPolicy` return typed states;
  they are bare strings natively, not JSON.
- Captured output from `Run` is decoded lossily by the native layer (invalid
  UTF-8 and NUL become U+FFFD); use `Spawn` for raw bytes.
