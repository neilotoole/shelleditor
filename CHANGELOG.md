# CHANGELOG

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.0.0/), and this project
adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

Breaking changes are annotated with ☢️.

## [v0.7.0] - Unreleased

This release adds `Notify` and `Stop`, which close a window in the `Running` check. It has no breaking changes.

### Added

- `Notify` and `Stop` are like `signal.Notify` and `signal.Stop`, for a program that handles signals itself: `Notify` relays signals to the program's channel, except a `SIGINT` or `SIGQUIT` that arrives while an editor runs, such as a Ctrl-C in the editor. Unlike checking `Running`, it gets this right even when the program's handler would only get to the signal after the editor has exited, as it can when a Ctrl-C quits the editor (for example `code --wait`), and with several editors at once. Each channel has its own `os/signal` subscription, so as with `signal.Stop`, Go stops catching a signal once no channel wants it. The filtering is best effort right as an editor starts or exits ([#3], [#4]).

### Fixed

- `Running` now stays true until `Launch` has restored the terminal ([#4]).

## [v0.6.0] - 2026-12-21

This release adds `Running`, for programs that handle `SIGINT` themselves. It has no breaking changes.

### Added

- `Running` reports whether `Launch` or `LaunchTempFile` is running an editor. A program that handles `SIGINT` itself, with `signal.Notify`, also receives the `SIGINT` from a Ctrl-C in the editor, since Go delivers a signal to every channel notified of it. While `Running` is true, the program's handler can leave `SIGINT` and `SIGQUIT` to the editor, as `Launch` does ([#2]).

## [v0.5.0] - 2026-12-21

This release fixes several bugs in how `Launch` runs the editor, and handles signals so that the caller's cleanup runs. It includes breaking changes (☢️), mostly to errors and signal handling. The minimum Go version is still 1.21.

### Changed

- ☢️ While the editor runs, `Launch` leaves `SIGINT` and `SIGQUIT` to the editor, as `git` does, and forwards `SIGTERM` and `SIGHUP` to it. If `SIGTERM` or `SIGHUP` arrives, `Launch` returns an error reporting it, even if the editor exits successfully, so the caller doesn't use content from an interrupted edit. Previously, any of these signals made `Launch` exit the program ([#1]).
- ☢️ An `EDITOR` value that needs a shell runs via `/bin/sh -c`, as with `git`, or `cmd /C` on Windows. Previously it ran via `$SHELL`, which on Windows is often a Git Bash path that can't be run, and which may quote differently than `sh` ([#1]).
- ☢️ Errors from `Launch` wrap the underlying error, so you can use `errors.Is(err, exec.ErrNotFound)`, or `errors.As` with `*exec.ExitError` to get the editor's exit status. Error messages now include the cause ([#1]).
- ☢️ If `LaunchTempFile` can't write the temporary file, it removes the file and returns an empty path. Previously it removed the file but returned its path ([#1]).
- Updated `github.com/moby/term` to v0.5.2 ([#1]).

### Deprecated

- `SetLogger` and the `logging` package. Nothing in `shelleditor` logs, so `SetLogger` now does nothing ([#1]).

### Removed

- ☢️ The packages under `pkg/k8s.io/`, which were copied from `kubectl` and are no longer used. This also removes the `github.com/mitchellh/go-wordwrap` dependency ([#1]).

### Fixed

- `Launch` no longer exits the program if it receives a termination signal while the editor runs, so the caller's deferred cleanup, such as removing the temporary file, runs ([#1]).
- An `EDITOR` value with runs of spaces, such as `code  --wait`, no longer passes empty arguments to the editor. A blank `EDITOR` falls back to the default editor ([#1]).
- When the editor runs via the shell, the file path is quoted for that shell. Previously the shell could expand `$` and backticks in the path ([#1]).
- On Windows, an `EDITOR` with a quoted editor path, or a file path with spaces, is passed to `cmd.exe` correctly. Previously Go's argument escaping mangled it ([#1]).
- `LaunchTempFile` checks the error from closing the temporary file, so it no longer misses a failed write ([#1]).

## [v0.4.1] - 2023-09-24

### Changed

- Updated dependencies.

## [v0.4.0] - 2023-09-24

### Changed

- ☢️ Uses the standard library's `log/slog` instead of `golang.org/x/exp/slog`, so `SetLogger` takes a `*log/slog.Logger`. The minimum Go version is 1.21 (was 1.20).

## [v0.3.2] - 2023-04-22

### Fixed

- README fix.

## [v0.3.1] - 2023-04-22

### Fixed

- README typo.

## [v0.3.0] - 2023-04-22

### Changed

- The example program sets a logger with `SetLogger`.

## [v0.2.0] - 2023-04-22

### Fixed

- CI workflow typo.

## [v0.1.0] - 2023-04-22

Initial release. `Editor`, `NewDefaultEditor`, `Launch`, `LaunchTempFile` and `SetLogger`, adapted from `kubectl`'s editor package, with fewer dependencies. Requires Go 1.20.

[#1]: https://github.com/neilotoole/shelleditor/pull/1
[#2]: https://github.com/neilotoole/shelleditor/pull/2
[#3]: https://github.com/neilotoole/shelleditor/issues/3
[#4]: https://github.com/neilotoole/shelleditor/pull/4

[v0.1.0]: https://github.com/neilotoole/shelleditor/releases/tag/v0.1.0
[v0.2.0]: https://github.com/neilotoole/shelleditor/compare/v0.1.0...v0.2.0
[v0.3.0]: https://github.com/neilotoole/shelleditor/compare/v0.2.0...v0.3.0
[v0.3.1]: https://github.com/neilotoole/shelleditor/compare/v0.3.0...v0.3.1
[v0.3.2]: https://github.com/neilotoole/shelleditor/compare/v0.3.1...v0.3.2
[v0.4.0]: https://github.com/neilotoole/shelleditor/compare/v0.3.2...v0.4.0
[v0.4.1]: https://github.com/neilotoole/shelleditor/compare/v0.4.0...v0.4.1
[v0.5.0]: https://github.com/neilotoole/shelleditor/compare/v0.4.1...v0.5.0
[v0.6.0]: https://github.com/neilotoole/shelleditor/compare/v0.5.0...v0.6.0
[v0.7.0]: https://github.com/neilotoole/shelleditor/compare/v0.6.0...v0.7.0
