# Changelog

All notable changes. Versions follow [semantic versioning](https://semver.org);
until 1.0, a minor release may change the configuration.

## 0.10.0 - 2026-12-20

### Added

- A key per stream. `stream new` makes the stream's producer key from the
  home's wallet (bcommon `contextkey`, label `blogs/stream/<stream>`), so a
  stream's records, trees and anchors no longer name the home's identity
  key, and two streams of one home cannot be tied together by their keys.
  The wallet makes the key again from the label: the home stores the label
  and the public key only. Fees still come from the home's coin pool and
  change returns to it (docs/limits.md says what that shows). `stream new`
  prints the stream's key on its `producer` and `host` lines; `doctor`
  prints each stream's key.
- `stream new` queues the stream for the principal's sealed index (bcommon
  `principal`, the wallet's organization of one in borg): two files,
  `borg-principal-default.json` and `borg-queue-default.json`, in the home.
  borg's `index` verbs commit the queue; blogs reaches no chain for it, and
  a stream is made even when the queue cannot be written.

### Changed

- bcommon v0.59.0 (was v0.51.0), for `contextkey` and `principal`.
- The Go package `produce`: `Options.Funder` is the key the coin pool is
  locked to, which pays every fee and takes every change output; nil is the
  stream's own signer, as before.

### Upgrading

- Nothing to do. A stream made before this version keeps the home's
  identity key, and its host line is unchanged. A stream made with this
  version needs its own host line (the one `stream new` prints): a host
  that names the home's identity key for it refuses its batches.

## 0.9.1 - 2026-12-16

### Fixed

- The arm64 image carried amd64 binaries. The builder stage set
  defaults on `TARGETOS` and `TARGETARCH`, which replace the platform
  BuildKit passes, so every platform was built for amd64. The arguments
  are now declared without a value, and the build fails if a binary's
  architecture is not its platform's.

## 0.9.0 - 2026-12-15

### Upgrading

- A home used from a container needs `BLOGS_HOST_ID` (a value that stays
  the same across restarts) before the upgrade, then one command with
  `-take-lease`: a container made again has a new host name and no machine
  identity, so the lease refuses it otherwise.

### Added

- A home is used from one host at a time. Besides the lock, which excludes
  other commands on the same host, the first command that takes a home
  writes a lease naming its host, and a command on another host is refused
  until it is run once with `-take-lease`. A container sets `host_id`
  (`-host-id`, `BLOGS_HOST_ID`), a value that stays the same across
  restarts, set in the environment or a flag: a `host_id` in a config
  file inside the home is refused. The lock is now taken before the coin
  pool is read, and `init` and `stream new` take it too.

### Changed

- bcommon v0.51.0 (was v0.50.0), for its `homelock` package. Its
  `resolve.IsPublic` also counts more reserved IPv6 prefixes as not public.

## 0.8.0 - 2026-12-09

### Changed

- bcommon v0.50.0 (was v0.40.0). A header source may be a BRC-100 wallet:
  `wallet:URL` asks the wallet's HTTP interface for the headers the wallet
  itself follows, each held to its proof of work. A source's tip is
  followed as it changes. No change to the records or the wire forms.
- Documentation: what each party learns.
- Documentation: the host pages lead with the Go module on overlay-engine,
  mounted when `OVERLAY_MODULES` names `blogs`.

## 0.7.3 - 2026-12-06

### Changed

- go-sdk v1.7.11 (was v1.7.8).

## 0.7.2 - 2026-11-25

### Changed

- The images are rebuilt on newer base images. No change to the command,
  the records or the host module.

## 0.7.1 - 2026-11-24

### Changed

- go-sdk v1.7.8 (was v1.7.5), bcommon v0.40.0 (was v0.37.0), bcommon's
  devkit v0.2.3. From v1.7.7 the SDK itself refuses the producer key alias
  the producer rule already refused; the rule and its vector stay.

## 0.7.0 - 2026-11-22

### Changed

- The TypeScript host module moves to `@bsv/sdk` 4.1.2 (was 2.7.1) and
  `@bsv/overlay` 2.8.0 (was 2.3.1).
- bcommon v0.37.0 (was v0.35.1).

## 0.6.7 - 2026-11-21

### Changed

- No change to the command, the records or the host module: the TypeScript
  package's version follows the tag.

Older versions: [Releases](https://github.com/lightwebinc/blogs/releases).
