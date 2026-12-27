# Configuration

Every setting the `blogs` command reads, every flag it takes, and the
variables of the three container images. The commands themselves are in
[usage.md](usage.md); the defaults and caps, with the reason for each, are in
[limits.md](limits.md).

## Where settings come from

Highest first:

1. the global flags, before the command (`blogs -network test read ...`);
2. `BLOGS_<KEY>` in the environment, the key in upper case
   (`BLOGS_HEADER_URL=woc:main`);
3. the config file;
4. the built-in defaults.

The config file is `-config PATH`, else `$BLOGS_HOME/config`, else
`$XDG_CONFIG_HOME/blogs/config`, else `~/.blogs/config`. Its grammar is one
`key = value` per line, `#` comments, blank lines ignored. A key it does not
define, a key given twice, or a line without `=` is an error, never ignored:
a misspelled key that was silently skipped would leave a setting at its
default with no sign the file was read.

The overlay hosts and the facade have no default on purpose: a default would
send a producer's objects, or a reader's questions, to a server nobody
configured. A command that needs one and finds none exits 2 naming the key.

The chain services do have defaults on mainnet and testnet, so that neither
a producer nor a reader needs a node or any infrastructure of its own: the
header source and the chain view are the public WhatsOnChain API, and the
broadcaster is GorillaPool's public arcade. Every one of them is a setting,
and a service you run is the stronger choice where you have one. A regtest
chain has no public services and so no defaults.

| Role | Key | mainnet | testnet | regtest |
| --- | --- | --- | --- | --- |
| Header source | `header_url` | `woc:main` | `woc:test` | none |
| Chain view | `chain` | `woc:main` (`asset:<asset>` when `asset` is set) | `woc:test` (likewise) | `asset:<asset>` |
| Broadcaster | `settle` | `arcade:main` | `arcade:test` | none |
| Fee rate | `fee_rate` | `100/1000` | `100/1000` | `100/1000` |

What is trusted, and what is checked:

- **Headers** come from a third party unless you run the source, but every
  header is hashed and must carry the proof of work its bits claim (on
  mainnet at least the network's floor), so a lie costs a mined block. A
  block-headers-service (`bhs:URL`) or an arcade's header server
  (`arcade:URL`) of your own removes the third party.
- **Transactions and proofs** from the chain view are checked: a
  transaction must hash to its txid, and every proof must verify against
  the header source.
- **"Unspent", "not known" and "not mined"** cannot be checked and are the
  chain view's word. WhatsOnChain tells an unknown output from an unspent
  one, and only its "unspent" answer is read as unspent. A node of your own
  (`chain = asset:URL`, or `spend=asset:URL` for its spend view alone)
  removes that trust.
- **Broadcast** is the broadcaster's policy and verdict. Arcade can answer
  "accepted" for a transaction whose input was already spent and mined, so
  its verdict is held to the chain view's spends.

WhatsOnChain's free tier allows 3 requests a second, and the chain view
paces itself to that. A busy archive or backfill may want an API key
(`woc_key`, with `woc_rate` set to its plan's rate) or a node.
The backend forms these keys accept are bcommon's: see [chain views](https://github.com/lightwebinc/bcommon/blob/main/docs/configuration.md#chain-views-nodeapi-interfaces).

## Keys

| Key | Variable | Default | Meaning |
| --- | --- | --- | --- |
| `arcade_key` | `BLOGS_ARCADE_KEY` | none | bearer token for the arcade or ARC installation `settle` names |
| `asset` | `BLOGS_ASSET` | none | a node's asset API base URL. With `chain` unset it is the chain view (`asset:<asset>`); on a regtest chain it is also where `fund` reads coinbase |
| `chain` | `BLOGS_CHAIN` | `woc:main`, `woc:test` by network (above) | the chain view: where transactions, proofs and spends are read. `woc:main`, `woc:test` (WhatsOnChain), `asset:URL` (a node), or several comma separated: `asset:URL,woc:main` asks the node first and WhatsOnChain for what it lacks; `woc:test,spend=asset:URL` takes spends from the node alone (a backend qualified by `tx=`, `proof=`, `spend=` or `known=` serves that one question). A `woc:` backend must name the configured network |
| `facade` | `BLOGS_FACADE` | none | mode `plane`: the overlay host or bridge a producer publishes to (its `/submit` route), from which the plane delivers to every subscribed host. Refused in mode `unicast` |
| `fee_dust` | `BLOGS_FEE_DUST` | `100` | the least change kept as an output, in satoshis; change below it goes to the fee |
| `fee_floor` | `BLOGS_FEE_FLOOR` | `100` | the least fee a transaction pays, in satoshis |
| `fee_max_rate` | `BLOGS_FEE_MAX_RATE` | `100/1000` | the highest rate paid, `SATS/BYTES`: a rate above it is lowered to it |
| `fee_max_tx` | `BLOGS_FEE_MAX_TX` | none | the most one transaction may pay in fee, in satoshis; a fee above it is refused, not paid |
| `fee_min_rate` | `BLOGS_FEE_MIN_RATE` | `100/1000` | with `fee_source = arc`: the lowest rate a published policy may set |
| `fee_policy_urls` | `BLOGS_FEE_POLICY_URLS` | the `settle` installation | with `fee_source = arc`: broadcasters whose published policy (`/v1/policy`, or `<path>/policy`) is read, comma separated; the highest rate among them is used |
| `fee_rate` | `BLOGS_FEE_RATE` | `100/1000` | the miner fee rate, `SATS/BYTES` as miners publish it (`1` alone is one satoshi a byte) |
| `fee_source` | `BLOGS_FEE_SOURCE` | `static` | `static` (`fee_rate`) or `arc`: the broadcaster's published rate, read once a run, held to `fee_min_rate` and `fee_max_rate`, falling back to its last good answer and then to `fee_rate` |
| `fund_mined_only` | `BLOGS_FUND_MINED_ONLY` | `false` | `true` refuses a payment `fund -beef` hands over that has not mined yet |
| `header_url` | `BLOGS_HEADER_URL` | `woc:main`, `woc:test` by network (above) | the header source every proof is checked against: `woc:main`, `woc:test` (public WhatsOnChain), `bhs:URL` (a block-headers-service), `arcade:URL` (an arcade's header server), `chaintracks:URL`, `wallet:URL` (a BRC-100 wallet's HTTP interface: the headers the wallet itself follows, each held to its work), or an overlay bridge's base URL (native `/v1/root/<height>` and `/v1/tip`) |
| `home` | `BLOGS_HOME` | `~/.blogs` | the producer home. `BLOGS_HOME` also moves the config file to `$BLOGS_HOME/config` |
| `host_id` | `BLOGS_HOST_ID` | none | this host's identity for the home's lease ([usage.md](usage.md#one-host-at-a-time)), in place of the machine identifier and host name: for a host with no lasting identity of its own, above all a container. Keep it the same across restarts (the deployment's name for the instance) and different between instances. Set it in the environment or a config file outside the home: the default config file is inside the home, which moves with it, and a `host_id` that moves makes two hosts one, so a `host_id` in a config file inside the home is refused (exit 2). Hashed before it is written |
| `hosts` | `BLOGS_HOSTS` | none | the overlay hosts, comma separated, at most 16: the hosts a reader asks, in order; in mode `unicast` every host a producer submits to; in mode `plane` the hosts other than `facade` every sweep is also sent to directly |
| `mode` | `BLOGS_MODE` | `plane` | `plane` or `unicast`: how a producer's objects reach the hosts ([unicast.md](unicast.md)) |
| `network` | `BLOGS_NETWORK` | `main` | `main`, `test` or `regtest`: the fund address prefix, the header source's proof-of-work floor, and the defaults above. A `woc:` header source or chain view must name the same network |
| `object_bound` | `BLOGS_OBJECT_BOUND` | `1048576` | the plane's object bound in bytes, at most 8388608; a carrier whose BEEF is larger is not published |
| `originator` | `BLOGS_ORIGINATOR` | `blogs` | the BRC-100 originator presented to the home's wallet and to the wallet `fund -pay` and `withdraw` use |
| `quorum` | `BLOGS_QUORUM` | `all` | mode `unicast`: how many hosts must take an object for it to count as published: `all`, `majority`, `one`, or a number up to the host count. A sweep always needs every host |
| `rpc` | `BLOGS_RPC` | none | a node's JSON-RPC URL, used only by `fund` without `-txid` or `-beef` (coinbase: only on a regtest chain you run, for development and tests) |
| `rpc_pass`, `rpc_user` | `BLOGS_RPC_PASS`, `BLOGS_RPC_USER` | `bitcoin` | the node's basic auth, for `rpc` and for `settle = rpc:` |
| `settle` | `BLOGS_SETTLE` | `arcade:main`, `arcade:test` by network (above) | the broadcaster that settles funding trees, anchors and sweeps: `arcade:main` or `arcade:test` (GorillaPool's public arcade), `arcade:URL` (an arcade installation, your own included), `arc:URL` (an ARC service; `/v1` is added to a URL with no path), `rpc:URL` (a node's `sendrawtransaction`) or `tcp:host:port` (bare EF to an ingress) |
| `timeout` | `BLOGS_TIMEOUT` | `15s` | bounds each request to a host, node or header source; `1s` to `5m` |
| `tx_source` | `BLOGS_TX_SOURCE` | none | the older name of a WhatsOnChain chain view, `woc:main` or `woc:test`: the chain view when neither `chain` nor `asset` is set |
| `wallet` | `BLOGS_WALLET` | `embedded` | where the identity key is held: `embedded` (`identity.json` in the home) or `wire:<URL>`, a BRC-100 wallet on this machine, loopback only: `http://` for the wallet wire, `json+http://` for a desktop wallet's JSON interface (BSV Desktop). Set before `init`; the coin pool stays in the home either way ([usage.md](usage.md#a-key-held-by-a-wallet)) |
| `wallet_url` | `BLOGS_WALLET_URL` | the `wallet` URL, if any | the BRC-100 wallet `fund -pay` pays from and `withdraw` pays back to, loopback only (`http://` or `json+http://`) |
| `woc_key` | `BLOGS_WOC_KEY` | none | a WhatsOnChain API key, sent with every WhatsOnChain request |
| `woc_rate` | `BLOGS_WOC_RATE` | `3` | WhatsOnChain requests a second, shared by every request of a run: its free tier's rate, or the rate of the plan `woc_key` belongs to |

## Examples

A producer on mainnet with no node, submitting to two hosts itself. The
chain services are the defaults:

```text
# ~/.blogs/config
network    = main
mode       = unicast
hosts      = https://logs-a.example.com,https://logs-b.example.com
quorum     = all
```

The same producer on testnet:

```text
network    = test
mode       = unicast
hosts      = https://logs-a.example.com,https://logs-b.example.com
```

On the multicast plane, submitting once to a facade the plane delivers from:

```text
network    = main
facade     = https://logs-a.example.com
hosts      = https://logs-a.example.com,https://logs-b.example.com
```

A producer with services of its own: a node for the chain view (WhatsOnChain
for what the node lacks), a block-headers-service for headers, its own
arcade to broadcast, and the fee rate that arcade publishes:

```text
network         = main
chain           = asset:http://node.example.com:8090,woc:main
header_url      = bhs:https://headers.example.com
settle          = arcade:https://arcade.example.com
fee_source      = arc
mode            = unicast
hosts           = https://logs-a.example.com,https://logs-b.example.com
```

A reader or auditor needs no node and no home; the hosts are the only
setting:

```text
network    = main
hosts      = https://logs-a.example.com,https://logs-b.example.com
```

The same reader as one command, with nothing on disk:

```console
$ BLOGS_HOSTS=https://logs-a.example.com blogs verify-interval app_qzxkvbmwtr 02c0ffee... 1
```

## Global flags

Before the command. Each sets the key of the same name for this run.

| Flag | Key |
| --- | --- |
| `-config PATH` | the config file (no key) |
| `-home DIR` | `home` |
| `-host-id ID` | `host_id` |
| `-hosts URLS` | `hosts` |
| `-chain SPEC` | `chain` |
| `-fee-floor SATS` | `fee_floor` |
| `-fee-max-rate SATS/BYTES` | `fee_max_rate` |
| `-fee-rate SATS/BYTES` | `fee_rate` |
| `-fee-source SRC` | `fee_source` |
| `-header-url SOURCE` | `header_url` |
| `-mode MODE` | `mode` |
| `-network NET` | `network` |
| `-quorum Q` | `quorum` |
| `-settle SPEC` | `settle` |
| `-take-lease` | no key: move the home's lease to this host, once ([usage.md](usage.md#one-host-at-a-time)) |
| `-timeout DUR` | `timeout` |
| `-tx-source SOURCE` | `tx_source` (the older name) |
| `-v` | verbose output on stderr (also accepted after the command) |
| `-version` | print the version and exit |

## Command flags

Flags may follow the positional arguments. `blogs <command> -h` prints them.

**`fund`**

| Flag | Default | |
| --- | --- | --- |
| `-pay SATS` | none | have a BRC-100 wallet on this machine pay SATS to the fund address and take the payment |
| `-wallet URL` | `wallet_url` | with `-pay`: the wallet that pays, loopback only |
| `-wallet-any` | off | with `-pay`, on a home whose key a wallet holds: pay from another wallet than the pinned one, with a warning |
| `-beef FILE` | none | import the payment to the fund address from its BEEF, binary or hex, as your wallet hands it over (`-` reads standard input): how a producer on mainnet or testnet is funded, with no lookup |
| `-mined-only` | `fund_mined_only` | with `-beef`: refuse a payment that has not mined yet |
| `-txid TXID` | none | import this mined payment to the fund address, read with its proof from the chain view |
| `-blocks N` | `101` | coinbase: only on a regtest chain you run (development and tests). Blocks to mine to the fund address |
| `-batch N` | `30` | coinbase: only on a regtest chain you run (development and tests). Blocks per `generatetoaddress` call |
| `-rescan` | off | coinbase: only on a regtest chain you run (development and tests). Re-read the last `-blocks` blocks for coinbase the pool lacks instead of mining |

**`withdraw`**

| Flag | Default | |
| --- | --- | --- |
| `-wallet URL` | `wallet_url` | the wallet paid, loopback only |
| `-wallet-any` | off | on a home whose key a wallet holds: pay another wallet than the pinned one, with a warning |
| `-sats N` | every free coin, less the fee | pay N satoshis and keep the change |
| `-yes` | off | pay; without it, print what would be paid |
| `-redeliver TXID` | none | hand a recorded withdrawal to the wallet again (sent first if it was not); takes no `-sats` or `-yes` |

**`produce <stream>`**: input and batching

| Flag | Default | |
| --- | --- | --- |
| `-file PATH` | stdin | read this file, from where the last run stopped |
| `-follow` | off | with `-file`: keep reading as it grows, through truncation and rotation |
| `-profile` | `full` | `full` (content in the record) or `digest` (content in `-content-dir`, a locator in the record) |
| `-encoding` | `lines` | `lines` or `gzip` |
| `-content-dir DIR` | none | `digest`: where content files are written, named by SHA-256 hex |
| `-url PREFIX` | none | `digest`, repeatable up to 4: an `https://` prefix the content's SHA-256 hex is appended to, as a fetch hint |
| `-max-bytes N` | by mode and profile | bytes of lines per batch ([limits.md](limits.md)) |
| `-max-lines N` | `10000` | lines per batch, at most 65536 |
| `-max-wait DUR` | `1s` | a batch is cut this long after its first line; `10ms` to `1h` |
| `-max-rate R` | `2` | batches a second, at most 50 |
| `-interval DUR` | `10m` | anchor once this long has passed since the last anchor; `1m` to `24h` |
| `-anchor-wait DUR` | `10m` | at the end of the input, wait this long for the last anchor to mine; `0` does not anchor at the end |
| `-unsafe` | `warn` | lines a terminal must be protected from: `warn` (publish and count) or `drop` |

**`produce`, `anchor` and `sweep`**: funding trees and anchors

| Flag | Default | |
| --- | --- | --- |
| `-poll DUR` | `5s` | how often proofs are asked for |
| `-tree-count N` | `100` | outputs per batch funding tree, at most 1000 |
| `-tree-sats N` | `1` | satoshis per batch funding output |
| `-ahead N` | `25` | mint the next batch tree at this many outputs left |
| `-anchor-tree-count N` | `8` | outputs per anchor fee tree, at most 1000 |
| `-anchor-tree-sats N` | `1000` | satoshis per anchor fee output |
| `-anchor-ahead N` | `2` | mint the next anchor fee tree at this many outputs left |
| `-anchor-batches N` | `4096` | anchor early once this many batches are unanchored, at most 65536 |

**`anchor <stream>`**: `-wait DUR` (default `10m`), how long to wait for the
anchors to mine.

**`sweep <stream>`**

| Flag | Default | |
| --- | --- | --- |
| `-retract-seqs A-B` | none | retract the batches at these seqs (or one seq) |
| `-retract-tree TXID` | none | retract every batch one batch tree funded |
| `-retire` | off | spend the unused outputs of every tree no longer in use back to the pool |
| `-yes` | off | build and settle the sweeps; without it, print the plan and change nothing |
| `-wait DUR` | `10m` | how long to wait for each sweep to mine |

**`read <stream> <producer>`**

| Flag | Default | |
| --- | --- | --- |
| `-from N`, `-to N` | `1`, `0` | the seq range; `-to 0` reads until no host holds the next seq |
| `-meta` | off | a line about each batch before its lines |
| `-json` | off | one JSON object per batch |
| `-ansi` | off | let color (SGR) through to the terminal |
| `-ascii` | by locale | print non-ASCII as `?` (the default when the locale is not UTF-8) |
| `-content-dir DIR` | none | repeatable: digest-only content named by SHA-256 hex |
| `-allow-host HOST` | none | repeatable: a host whose locator hints may be fetched over HTTPS |

**`verify-interval <stream> <producer> <n>`**: `-archive DIR`, an archive
directory (`blogs archive -dir`) asked before the hosts.

**`backfill <stream> <producer>`**

| Flag | Default | |
| --- | --- | --- |
| `-from URL` | every configured host but the one filled | the sibling to copy from |
| `-to URL` | every configured host in turn | the host to fill |
| `-seqs A-B` | none | a seq range, or one seq |
| `-interval K` | none | fill the anchor chain to interval K and the seqs it covers |
| `-anchors K` | none | fill the anchor chain 1 to K |
| `-sweeps` | off | carry sweeps found on chain (needs `chain` and `header_url`) |

**`archive <stream> <producer>`**

| Flag | Default | |
| --- | --- | --- |
| `-dir DIR` | none | the archive's directory (required) |
| `-host URL` | the first configured host | the host to follow |
| `-follow` | off | a pass every `-poll` until interrupted |
| `-poll DUR` | `30s` | with `-follow`, the time between passes |
| `-recheck N` | `1024` | stored seqs each pass asks the host about again, 0 to 65536 |
| `-recheck-all` | off | ask about every stored seq in this pass |
| `-content-dir DIR`, `-allow-host HOST` | none | as for `read` |

**`ingest`** and **`gateway`**: the logging backend's flags are in
[backend.md](backend.md). `ingest` takes `produce`'s batching flags
(`-encoding`, `-max-bytes`, `-max-lines`, `-max-wait`, `-max-rate`,
`-interval`) and its funding flags, with trees of 32 outputs
(`-tree-count`) and the next minted ahead at 24 (`-ahead`); `gateway`
listens on `127.0.0.1:3101` (`-listen`) and measures retained bytes every
`1m` (`-meter`).

`init`, `stream new`, `stream list`, `doctor` and `version` take no flags
beyond `-v`.

## Container images

| Image | What it runs |
| --- | --- |
| `ghcr.io/lightwebinc/blogs` | the `blogs` command as its entrypoint, as uid 65532 (`nonroot`) on a distroless base. It exposes no port: only `ingest` and `gateway` listen, where their flags say |
| `ghcr.io/lightwebinc/blogs-host` | a reference overlay host with the blogs module built in ([self-host.md](self-host.md)) |
| `ghcr.io/lightwebinc/blogs-devchain` | the local development chain on port 8080: a private regtest chain for the sandbox, never for a network |

Each carries `LICENSE`, `NOTICE` and `LICENSE-THIRD-PARTY` under
`/usr/share/doc/blogs/`.

**The command image.** No setting is baked in; the chain services take their
defaults (above). Pass settings as `BLOGS_<KEY>`
variables, or mount a config file. The producer home is
`/home/nonroot/.blogs`, which the image carries empty, owned by nonroot and
mode 0700, so a new named volume mounted there starts with the right owner:

```console
$ docker run --rm -e BLOGS_HOST_ID=producer-1 -v blogs-home:/home/nonroot/.blogs ghcr.io/lightwebinc/blogs init
$ docker run --rm -e BLOGS_HOST_ID=producer-1 -v blogs-home:/home/nonroot/.blogs ghcr.io/lightwebinc/blogs fund -txid 6f1e...a9c2
```

A bind mount keeps the host directory's owner instead: make it writable by
uid 65532, or run with `--user`.

Each `docker run --rm` is a new container, with a new host name and no
machine identity, so the home's lease would refuse the second one: set
`BLOGS_HOST_ID` to a value that stays the same for this instance, as above,
and run once with
`-take-lease` when an existing home first gets one
([usage.md](usage.md#one-host-at-a-time)).

**The host image.**

| Variable | Default | |
| --- | --- | --- |
| `BLOGS_STREAMS` | required | the streams the host keeps: a comma list of `<stream>=<key>[+<key>...]` or `<stream>=open`, as `blogs stream new` prints it. Empty: the image exits 64 |
| `OVERLAY_TOPICS` | derived | `tm_log_<stream>` for each entry of `BLOGS_STREAMS`. Set it only to carry other topics beside them, and then list every blogs topic too |
| `OVERLAY_ADMIN_TOKEN` | random per start | bearer token for the host's `/admin` routes |
| `OVERLAY_MODULES` | `/app/modules/blogs/blogs-module.js` | set by the image |
| `BLOGS_KEEP_DAYS` | unset: keep everything | days a proven batch is kept, at least 1 ([host.md](host.md#retention)) |
| `BLOGS_STATE_DIR` | `/var/lib/blogs` when `BLOGS_KEEP_DAYS` is set | the directory of the retention state; mount a volume there |

The other `OVERLAY_*` variables (database, header source, network, sync
peers) are the reference overlay host's own. `deploy/compose.yaml` sets them
from the variables in [self-host.md](self-host.md#2-start-it): `HOST`,
`HEADERS`, `NETWORK`, `ADMIN_TOKEN`, `SYNC_PEERS`, `DB_PASSWORD`,
`DB_BUFFER_POOL` and `BLOGS_HOST_IMAGE`.

**The devchain image.** Its entrypoint is `devchain -journal
/var/lib/devchain/journal`; mount a volume at `/var/lib/devchain` so the
chain survives a restart.

| Flag | Default | |
| --- | --- | --- |
| `-listen ADDR` | `:8080` | address to serve on |
| `-height N` | `700` | the tip's height before anything is mined |
| `-journal FILE` | none | append every accepted RPC call to this file and replay it at start |
| `-version` | off | print the version and exit |
