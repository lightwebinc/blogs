# Changelog

All notable changes. Versions follow [semantic versioning](https://semver.org);
until 1.0, a minor release may change the configuration.

## 0.12.1 - 2027-01-02

### Changed

- Pins bcommon v0.69.0 (was v0.59.0), the latest release.
- Dependency, toolchain and CI updates, and documentation brought current
  with the code.

## 0.12.0 - 2026-12-20

### Fixed

- A payment held until it mines (`fund -pay` from a wallet paying from coin
  with no block yet, or `fund -beef`) now becomes free coin for `withdraw`:
  `withdraw` collects the proof of each held payment first, checked against
  the header source, as `produce` does. Before, a home that only funded and
  withdrew kept such a payment for good.
- `fund -txid TXID` on a payment the pool already holds takes it in once it
  mines (it records the proof), and says when it has no block yet. Before,
  it added nothing.
- `withdraw` pays the network's rate with a floor of 1 satoshi and keeps
  change of 15 satoshis or more (the payment fees ruled for O26), where
  `fee_floor` and `fee_dust` are not set: a one-coin withdrawal paid the
  100 satoshi floor of a token's transaction.
- `fund -pay` names the payment's txid when it succeeds.
- `withdraw -sats N` with N near the top of the 64-bit range is refused;
  the sum of N and the fee wrapped to a small number and passed the check.
- A held payment whose proof does not check against the header source
  stays held, and `fund -txid` says so rather than "no block yet". A proof
  that checks and cannot be recorded stops the command before anything is
  spent.

## 0.11.0 - 2026-12-20

### Added

- `fund -pay SATS [-wallet URL]`: a BRC-100 wallet on this machine
  (loopback only; `json+http://` for BSV Desktop, `http://` for the wallet
  wire) pays the fund address and hands the payment over, which is taken
  as `fund -beef` takes it. No more copying an address out and a txid back.
- `withdraw [-sats N] [-yes]`: pays the pool's free coin (mined coins locked
  to the fund key; never a stream's funding trees, coin a command took, or
  anything unmined) back to that wallet as a BRC-29 payment to its identity
  key. It takes no address or key, spends nothing without `-yes`, records
  the withdrawal in `withdrawals/<txid>.json` before its coins leave the
  pool and before it is sent, and `-redeliver TXID` hands it to the wallet
  again. A withdrawal a stopped run recorded and did not send is sent by
  the next `withdraw -yes`.
- `wallet = wire:<URL>`: the identity key stays in a BRC-100 wallet on this
  machine; `init` pins the key the wallet answers (`keyholder.json`) and
  writes none. The coin pool stays in the home. Stream keys are made from
  the wallet and sign in the process, so the produce rate is unchanged.
- Config keys `wallet` and `wallet_url`. `doctor` shows the wallet, and any
  withdrawal not sent or not taken by the wallet.

### Changed

- A command that finds the home held by another waits for it, up to 30
  seconds, and says so. It failed at once before.
- `fund -pay` asks the wallet to pay before it locks the home, and locks it
  only to take the payment; a stop in between is finished with `fund -txid`.
  A running `produce` or `ingest` holds the home, so `fund` refuses while
  one runs (before anything is paid): stop the producer to top up.
- `fund -txid`, and `fund -beef` when `chain` is set, leave out an output
  the chain view shows spent.
  A payment of another amount is taken, warned, and exits 1.
- `fund -pay` and `withdraw` hold the wallet to the home's pin;
  `-wallet-any` uses another, with a warning. On a home whose key a wallet
  holds, `produce` and `ingest` ask the wallet again before each batch,
  anchor and funding-tree recovery, and stop on another identity key.
- `withdraw` takes a withdrawal's coins out of the pool in the step that
  records it, and pays no coin a record still names (an unsent withdrawal,
  a pending funding tree, a sweep in flight). A signed payment whose fee the
  chosen coins do not cover takes one more coin, once.
- `scripts/plane-demo.env.example` reads headers from the host's bheaderd
  (`http://127.0.0.1:8090`); the bridge's header API it named is retired.

### Upgrading

- Nothing to do. An embedded home stays embedded; a home on a wallet is
  made with `init`, and a home cannot move between the two.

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
