# Changelog

## [Unreleased]

## [0.3.0] - 2026-12-29

Released as `sdk/v0.3.0`.

### Added

- `Client.ActiveSandboxes` lists up to 100 active leases for the caller with Atoll v0.12.0 or later. If the server ignores the filter, the error matches `errors.ErrUnsupported`.

## [0.2.0] - 2026-12-27

Released as `v0.2.0`.

### Added

- Read CPU, memory, PIDs and block I/O of a running workload with Sandbox.Stats.

## [0.1.0] - 2026-12-27

- First version.
