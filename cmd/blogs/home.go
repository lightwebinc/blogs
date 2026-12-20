package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/bsv-blockchain/go-sdk/chainhash"
	base58 "github.com/bsv-blockchain/go-sdk/compat/base58"
	ec "github.com/bsv-blockchain/go-sdk/primitives/ec"
	"github.com/bsv-blockchain/go-sdk/transaction/chaintracker"
	"github.com/bsv-blockchain/go-sdk/wallet"

	"github.com/lightwebinc/bcommon/bwallet"
	"github.com/lightwebinc/bcommon/feepolicy"
	"github.com/lightwebinc/bcommon/guard"
	"github.com/lightwebinc/bcommon/headers"
	"github.com/lightwebinc/bcommon/homelock"
	"github.com/lightwebinc/bcommon/jsonwallet"
	"github.com/lightwebinc/bcommon/mint"
	"github.com/lightwebinc/bcommon/nodeapi"
	"github.com/lightwebinc/bcommon/publish"
	"github.com/lightwebinc/bcommon/termsafe"
	"github.com/lightwebinc/bcommon/wirewallet"

	"github.com/lightwebinc/bcommon/unicast"
	"github.com/lightwebinc/blogs/internal/config"
	"github.com/lightwebinc/blogs/internal/limits"
	"github.com/lightwebinc/blogs/internal/logrec"
	"github.com/lightwebinc/blogs/internal/produce"
	"github.com/lightwebinc/blogs/internal/state"
)

// homeWallet is a home's identity and coin: the identity key's wallet as
// a Signer, and the home's pool. The wallet is the home's embedded one, or
// a BRC-100 wallet of its own (config key wallet = wire:<URL>) that holds
// the key; the pool is in the home either way.
type homeWallet struct {
	signer *bwallet.Signer
	Pool   *bwallet.Pool
	// Wire is the URL of the wallet that holds the key; empty for an
	// embedded home.
	Wire string
}

// recheck is a check that the wallet holding the key still answers the
// identity key the home was opened under, for produce and ingest to ask at
// each batch and anchor; nil for an embedded home.
func (w *homeWallet) recheck(timeout time.Duration) func(context.Context) error {
	if w.Wire == "" {
		return nil
	}
	want := hex.EncodeToString(w.signer.Identity.Compressed())
	return func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		id, err := wirewallet.IdentityKeyOf(ctx, w.signer.Interface, w.signer.Originator)
		if err != nil {
			return fmt.Errorf("the wallet at %s, asked for its identity key before signing: %w", w.Wire, err)
		}
		if got := hex.EncodeToString(id.Compressed()); got != want {
			return refused("the wallet at %s now answers identity key %s, and this home is pinned to %s: stopped before signing anything under another key", w.Wire, got, want)
		}
		return nil
	}
}

// Signer is the identity key's wallet.
func (w *homeWallet) Signer() *bwallet.Signer { return w.signer }

// Wallet is the BRC-100 wallet that holds the identity key: what context
// keys are derived from.
func (w *homeWallet) Wallet() wallet.Interface { return w.signer.Interface }

// Originator is the originator presented to the wallet.
func (w *homeWallet) Originator() string { return w.signer.Originator }

// Mainnet reports whether addresses are rendered for mainnet.
func (w *homeWallet) Mainnet() bool { return w.signer.Mainnet }

// FundAddress is the home's fund address.
func (w *homeWallet) FundAddress() (string, error) { return w.signer.FundAddress(w.signer.Mainnet) }

// keyholderFile is where a home whose key is held by a wallet of its own
// names that wallet and pins its identity key.
const keyholderFile = "keyholder.json"

// walletPin is keyholderFile.
type walletPin struct {
	Wallet   string `json:"wallet"`
	Identity string `json:"identity"`
}

// dialWallet reaches the wallet config key wallet names, and asks it for
// its identity key.
func (g *global) dialWallet(ctx context.Context) (wallet.Interface, *ec.PublicKey, error) {
	url := g.cfg.WireURL()
	if url == "" {
		return nil, nil, usage("wallet %q is neither embedded nor wire:<URL>", termsafe.Abbrev(g.cfg.Wallet))
	}
	w, err := openWire(g.cfg.Originator, url, g.cfg.Timeout)
	if err != nil {
		return nil, nil, usage("wallet %s: %v", url, err)
	}
	id, err := wirewallet.IdentityKeyOf(ctx, w, g.cfg.Originator)
	if err != nil {
		return nil, nil, fmt.Errorf("the wallet at %s: %w", url, err)
	}
	return w, id, nil
}

// openWire opens the wallet that holds a home's key. Tests replace it.
var openWire = func(originator, url string, timeout time.Duration) (wallet.Interface, error) {
	return jsonwallet.Open(originator, url, timeout)
}

// openWallet opens the home's wallet: the embedded one, or the wallet
// config key wallet names, held to the identity key the home pinned when
// it was made.
func (g *global) openWallet() (*homeWallet, error) {
	mainnet := g.cfg.Network == "main"
	if g.cfg.WireURL() == "" {
		if _, err := os.Stat(filepath.Join(g.cfg.Home, keyholderFile)); err == nil {
			return nil, usage("the home %s keeps its key in a wallet of its own (%s): set wallet to that wallet", g.cfg.Home, keyholderFile)
		}
		e, err := bwallet.Open(g.cfg.Home, produce.Profile)
		if err != nil {
			return nil, fmt.Errorf("open the producer home %s: %w (run `blogs init`)", g.cfg.Home, err)
		}
		e.Originator = g.cfg.Originator
		e.Mainnet = mainnet
		if g.locked {
			if err := holdWithdrawn(g.cfg.Home, e.Pool); err != nil {
				return nil, err
			}
		}
		return &homeWallet{signer: e.Signer(), Pool: e.Pool}, nil
	}
	b, err := os.ReadFile(filepath.Join(g.cfg.Home, keyholderFile))
	if err != nil {
		return nil, fmt.Errorf("open the producer home %s: %w (run `blogs init` with wallet set)", g.cfg.Home, err)
	}
	var pin walletPin
	if err := json.Unmarshal(b, &pin); err != nil {
		return nil, fmt.Errorf("%s: %w", keyholderFile, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), g.cfg.Timeout)
	defer cancel()
	w, id, err := g.dialWallet(ctx)
	if err != nil {
		return nil, err
	}
	if got := hex.EncodeToString(id.Compressed()); got != pin.Identity {
		return nil, refused("the wallet at %s answers identity key %s, and this home was made around %s: it is not this home's wallet", g.cfg.WireURL(), got, pin.Identity)
	}
	pool, err := bwallet.OpenPool(g.cfg.Home, produce.Profile)
	if err != nil {
		return nil, fmt.Errorf("open the producer home %s: %w", g.cfg.Home, err)
	}
	if g.locked {
		if err := holdWithdrawn(g.cfg.Home, pool); err != nil {
			return nil, err
		}
	}
	s := &bwallet.Signer{Interface: w, Identity: id, Originator: g.cfg.Originator, Mainnet: mainnet, Profile: produce.Profile}
	return &homeWallet{signer: s, Pool: pool, Wire: g.cfg.WireURL()}, nil
}

// initWire makes a home whose key is held by the wallet config key wallet
// names: no key is written, the wallet's identity key is pinned, and the
// pool is the home's own. It is called with the home's lock held.
func (g *global) initWire() (*homeWallet, error) {
	if _, err := os.Stat(filepath.Join(g.cfg.Home, "identity.json")); err == nil {
		return nil, usage("the home %s holds an embedded key (identity.json): a home's key is in one place", g.cfg.Home)
	}
	ctx, cancel := context.WithTimeout(context.Background(), g.cfg.Timeout)
	defer cancel()
	_, id, err := g.dialWallet(ctx)
	if err != nil {
		return nil, err
	}
	pin := walletPin{Wallet: g.cfg.Wallet, Identity: hex.EncodeToString(id.Compressed())}
	path := filepath.Join(g.cfg.Home, keyholderFile)
	if b, err := os.ReadFile(path); err == nil {
		var was walletPin
		if json.Unmarshal(b, &was) == nil && was.Identity != pin.Identity {
			return nil, refused("the wallet answers identity key %s, and this home was made around %s", pin.Identity, was.Identity)
		}
		g.say("the home %s exists; left as it is", g.cfg.Home)
	} else {
		b, _ := json.MarshalIndent(pin, "", "  ")
		if err := writeFileAtomic(path, append(b, '\n')); err != nil {
			return nil, err
		}
		fmt.Fprintln(g.stdout, "created", g.cfg.Home, "around the identity key of the wallet at", g.cfg.WireURL())
	}
	w, err := g.openWallet()
	if err != nil {
		return nil, err
	}
	return w, w.Pool.Save()
}

// writeFileAtomic writes data to path through a temporary file and a
// rename, mode 0600.
func writeFileAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	_, werr := tmp.Write(data)
	serr := tmp.Sync()
	cerr := tmp.Close()
	if err := errors.Join(werr, serr, cerr); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Chmod(name, 0o600); err != nil {
		_ = os.Remove(name)
		return err
	}
	return os.Rename(name, path)
}

// lockHome takes the home's lock: one command that spends from the pool at
// a time, on one host. It is taken before the wallet is opened, because the
// pool is read into memory then and written back whole: a pool read before
// the lock is one another command may spend in between. The lease names the
// host that uses the home; another host is refused until -take-lease.
//
// A home another command holds is waited for, up to lockWait, and the wait
// is said: a fund or withdraw that is importing or recording holds it for
// moments, so a producer started meanwhile waits for it and says so rather
// than failing. No command holds the lock while a wallet waits for its user
// to approve: fund -pay asks the wallet to pay before it takes the lock.
func (g *global) lockHome() (func(), error) {
	opt := homelock.Options{TakeLease: g.takeLease, Override: "-take-lease", HostID: g.cfg.HostID}
	unlock, err := homelock.Lock(context.Background(), g.cfg.Home, opt)
	if errors.Is(err, homelock.ErrInUse) {
		g.say("the home %s is in use by another blogs command: waiting up to %s for it", g.cfg.Home, lockWait)
		opt.Wait = lockWait
		unlock, err = homelock.Lock(context.Background(), g.cfg.Home, opt)
	}
	switch {
	case errors.Is(err, homelock.ErrInUse):
		return nil, usage("another blogs command is using the home %s, still after %s (one produce, anchor or fund at a time; run another producer from another home)", g.cfg.Home, lockWait)
	case errors.Is(err, homelock.ErrLeased):
		return nil, usage("%v", err)
	case errors.Is(err, fs.ErrNotExist):
		return nil, usage("no producer home at %s (run `blogs init`)", g.cfg.Home)
	case err != nil:
		return nil, fmt.Errorf("lock the home %s: %w", g.cfg.Home, err)
	}
	g.locked = true
	return func() {
		g.locked = false
		unlock()
	}, nil
}

// node is the configured node, for coinbase on a regtest chain you run:
// its JSON-RPC and its asset API (asset, or a chain view that is one node).
func (g *global) node() (*nodeapi.RPC, *nodeapi.Asset, error) {
	base := g.cfg.Asset
	if kind, rest, _ := strings.Cut(g.cfg.Chain, ":"); base == "" && kind == "asset" && !strings.Contains(rest, ",") {
		base = rest
	}
	if base == "" || g.cfg.RPC == "" {
		return nil, nil, usage("coinbase needs a node: configure rpc and asset (config keys rpc, asset); on mainnet or testnet, pay the fund address from your own wallet and run `blogs fund -txid TXID` or `blogs fund -beef FILE`")
	}
	rpc := &nodeapi.RPC{URL: g.cfg.RPC, User: g.cfg.RPCUser, Pass: g.cfg.RPCPass, ID: "blogs"}
	return rpc, &nodeapi.Asset{Base: base}, nil
}

// chain is the configured chain view, every proof it answers checked
// against the header source, and that header source.
func (g *global) chain() (*nodeapi.Sources, *headers.Client, error) {
	hc, err := g.headerClient()
	if err != nil {
		return nil, nil, err
	}
	if g.cfg.Chain == "" {
		return nil, nil, usage("no chain view: set chain (or -chain): woc:main, woc:test, or asset:URL for a node")
	}
	src, err := nodeapi.ParseChain(g.cfg.Chain, nodeapi.ChainOptions{Headers: hc, WoCKey: g.cfg.WoCKey, WoCRate: g.cfg.WoCRate, Client: httpClient})
	if err != nil {
		return nil, nil, usage("chain %s: %v", g.cfg.Chain, err)
	}
	if wocBase != "" {
		for _, t := range src.Tx {
			if w, ok := t.(*nodeapi.WoC); ok {
				w.Base, w.Rate = strings.TrimRight(wocBase, "/")+"/"+w.Network, 1000
			}
		}
	}
	return src, hc, nil
}

// fees is the fee policy for this run (feepolicy): static at the
// configured rate, by default the network's 100 satoshis per 1000 bytes,
// or the broadcaster's published policy with fee_source = arc, whose URLs
// default to the arcade or ARC installation settle names. from says where
// a live rate came from, and is empty for a static one.
func (g *global) fees(ctx context.Context, arcade *publish.Arcade) (f mint.Fees, from string, err error) {
	fc, err := g.cfg.FeeConfig()
	if err != nil {
		return mint.Fees{}, "", usage("%v", err)
	}
	live := fc.Source != "" && fc.Source != feepolicy.SourceStatic
	if live && len(fc.PolicyURLs) == 0 && arcade != nil {
		fc.PolicyURLs = []string{arcade.Base}
	}
	src, err := fc.Build(mint.DefaultFees)
	if err != nil {
		return mint.Fees{}, "", usage("%v (config keys fee_*)", err)
	}
	if f, err = src.Fees(ctx); err != nil {
		return mint.Fees{}, "", err
	}
	if a, ok := src.(*feepolicy.ARC); ok {
		st := a.Status()
		from = fmt.Sprintf("%s (%s", strings.Join(fc.PolicyURLs, ", "), st.Source)
		if st.Err != nil {
			from += ": " + st.Err.Error()
		}
		from += ")"
	}
	return f, from, nil
}

// payFloor and payDust are the fee floor and the dust threshold of a plain
// payment (a withdrawal), as ruled for payments (O26): floor 1 satoshi,
// change of 15 or more kept. The default policy's floor and dust are 100,
// padding for a token's transaction, whose fee coin is sized ahead of
// signing; a payment's fee is measured on the signed transaction, so that
// padding is only cost (a one-coin withdrawal paid 100 where the rate asks
// about 20).
const (
	payFloor = 1
	payDust  = 15
)

// paymentFees is the fee policy for a transaction that only moves coin:
// the policy in force with its floor and dust lowered to payFloor and
// payDust where the configuration does not set them. A floor or dust the
// operator set stands.
func (g *global) paymentFees(ctx context.Context, arcade *publish.Arcade) (mint.Fees, error) {
	f, _, err := g.fees(ctx, arcade)
	if err != nil {
		return f, err
	}
	fc, err := g.cfg.FeeConfig()
	if err != nil {
		return f, usage("%v", err)
	}
	if fc.Floor == nil && f.Floor > payFloor {
		f.Floor = payFloor
	}
	if fc.Dust == nil {
		if d := f.Dust; d == 0 || d > payDust {
			f.Dust = payDust
		}
	}
	return f, nil
}

// collectHeld records the proof of each payment the pool holds with no
// block yet (all of them, or only the txids named), once the chain view
// has one that holds against the header source. It returns the outputs
// made spendable and the txids whose proof the chain view gave and the
// header source did not confirm. A payment with no block yet, or one whose
// proof does not check, stays held and is asked about again by a later
// command. A proof that checks and cannot be recorded stops the run: the
// pool in memory may then differ from the pool on disk, so nothing may be
// spent from it.
func (g *global) collectHeld(ctx context.Context, pool *bwallet.Pool, chain nodeapi.ProofSource, hc chaintracker.ChainTracker, only ...string) (n int, unchecked []string, err error) {
	for _, txid := range pool.UnprovenTxids() {
		if len(only) > 0 && !slices.Contains(only, txid) {
			continue
		}
		mp, height, perr := chain.Proof(ctx, txid)
		if errors.Is(perr, nodeapi.ErrProofRefused) {
			// The chain view checks the proof it serves against the
			// header source itself, and refused this one.
			g.say("payment %s: the chain view's proof does not check against the header source; it stays held", txid)
			unchecked = append(unchecked, txid)
			continue
		}
		if perr != nil || mp == nil {
			continue
		}
		id, herr := chainhash.NewHashFromHex(txid)
		if herr != nil {
			continue
		}
		// Checked again here: a chain view that does not check what it
		// serves must not make a coin spendable either.
		if ok, verr := mp.Verify(ctx, id, hc); verr != nil || !ok {
			g.say("payment %s: the chain view's proof does not check against the header source; it stays held", txid)
			unchecked = append(unchecked, txid)
			continue
		}
		k, perr := pool.Prove(txid, mp.Hex(), height)
		if perr != nil {
			return n, unchecked, fmt.Errorf("payment %s mined, and its proof could not be recorded (nothing is spent; run again): %w", txid, perr)
		}
		if k > 0 {
			g.say("payment %s mined at height %d: %d coin(s) ready", txid, height, k)
		}
		n += k
	}
	return n, unchecked, nil
}

// legs are the endpoints a producer publishes and settles through. The
// hosts and the facade have no default; the chain view, header source and
// broadcaster default to the public services on mainnet and testnet.
func (g *global) legs() (produce.Legs, error) {
	var l produce.Legs
	chain, hc, err := g.chain()
	if err != nil {
		return l, err
	}
	l.Chain, l.Tip = chain, hc
	switch g.cfg.Mode {
	case config.ModeUnicast:
		if g.cfg.Facade != "" {
			return l, usage("facade is for mode plane; mode unicast submits to every host in hosts, so leave facade unset")
		}
		if len(g.cfg.Hosts) == 0 {
			return l, usage("hosts must be configured (config key hosts, or -hosts): mode unicast submits to each of them")
		}
		need, err := config.Need(g.cfg.Quorum, len(g.cfg.Hosts))
		if err != nil {
			return l, usage("%v (config key quorum)", err)
		}
		l.Hosts = &unicast.Set{Hosts: g.cfg.Hosts, Need: need, Retries: produce.Retries, HTTP: httpClient,
			Note: g.say, Verbose: g.verbose}
	default:
		if g.cfg.Facade == "" {
			return l, usage("facade must be configured (config key facade): the overlay host a producer publishes to (or set mode = unicast to submit to every host in hosts)")
		}
		l.Facade = &publish.Facade{Base: g.cfg.Facade}
		// Every sweep also goes directly to the hosts other than the
		// facade, so a host off the plane is not left serving what a
		// sweep retracted.
		var direct []string
		for _, h := range g.cfg.Hosts {
			if strings.TrimRight(h, "/") != strings.TrimRight(g.cfg.Facade, "/") {
				direct = append(direct, h)
			}
		}
		if len(direct) > 0 {
			l.SweepHosts = &unicast.Set{Hosts: direct, Need: len(direct), Retries: produce.Retries, HTTP: httpClient,
				Note: g.say, Verbose: g.verbose}
		}
	}
	if g.cfg.Settle == "" {
		return l, usage("settle must be configured (config key settle): arcade:URL, arc:URL, rpc:URL or tcp:host:port; a regtest chain has no public broadcaster")
	}
	// Arcade's verdict is held to the chain view's spends, so a
	// transaction whose input another already spent is refused whatever
	// arcade answered.
	l.Settler, l.Arcade, err = publish.ParseSettler(g.cfg.Settle, publish.SettleOptions{Key: g.cfg.ArcadeKey,
		RPCUser: g.cfg.RPCUser, RPCPass: g.cfg.RPCPass, RPCID: "blogs", Spends: chain})
	if err != nil {
		return l, usage("settle must be arcade:main, arcade:test, arcade:URL, arc:URL, rpc:URL or tcp:host:port (config key settle): %v", err)
	}
	return l, nil
}

const initHelp = `usage: blogs init

Create the producer home (mode 0700): an identity key and an empty coin
pool. Print the identity key and the fund address for the configured
network. A home that exists is left alone and printed.`

func cmdInit(_ context.Context, g *global, args []string) error {
	fs := g.flagSet("init", initHelp)
	if pos, err := parse(fs, args); err != nil {
		return err
	} else if len(pos) > 0 {
		return usage("init takes no arguments")
	}
	// The lock is taken before the identity and pool are written, so two
	// inits at once cannot each make an identity in one home.
	if err := os.MkdirAll(g.cfg.Home, 0o700); err != nil {
		return err
	}
	unlock, err := g.lockHome()
	if err != nil {
		return err
	}
	defer unlock()
	var w *homeWallet
	if g.cfg.WireURL() != "" {
		if w, err = g.initWire(); err != nil {
			return err
		}
	} else {
		if _, err := os.Stat(filepath.Join(g.cfg.Home, keyholderFile)); err == nil {
			return usage("the home %s keeps its key in a wallet of its own (%s): set wallet to that wallet", g.cfg.Home, keyholderFile)
		}
		_, err := bwallet.Create(g.cfg.Home, produce.Profile)
		switch {
		case errors.Is(err, bwallet.ErrIdentityExists):
			g.say("the home %s exists; left as it is", g.cfg.Home)
		case err != nil:
			return err
		default:
			fmt.Fprintln(g.stdout, "created", g.cfg.Home)
		}
		if w, err = g.openWallet(); err != nil {
			return err
		}
	}
	if err := os.Chmod(g.cfg.Home, 0o700); err != nil {
		return err
	}
	addr, err := w.FundAddress()
	if err != nil {
		return err
	}
	fmt.Fprintf(g.stdout, "identity     %s\nfund address %s (%s)\n", w.Signer().IdentityHex(), addr, g.cfg.Network)
	return nil
}

const fundHelp = `usage: blogs fund -pay SATS [-wallet URL]
       blogs fund -txid TXID
       blogs fund -beef FILE|-  [-mined-only]
       blogs fund [-blocks N] [-batch N] [-rescan]   (coinbase: only on a regtest chain you run)

-pay has a BRC-100 wallet on this machine (wallet_url, -wallet URL, or
the wallet a home on one holds its key in; loopback only, http for the
wallet wire, json+http for a desktop wallet) pay SATS to the fund address
and hand the payment back; it is taken as -beef takes it. The wallet asks
its user first, picks its own coins and keeps its change.

Otherwise, import a payment to the fund address that init printed, and add
every output it pays to that address to the pool. This is how a producer on
mainnet or testnet is funded, with no node: send BSV from your own wallet
to the fund address, then either

  blogs fund -beef payment.beef    the payment as BEEF, as your wallet
                                   hands it over (a file, or - for stdin)
  blogs fund -txid TXID            once it has one confirmation

-beef reads nothing from the network: the payment's proof, or for one not
mined yet its parents' proofs, are checked against the header source. A
payment not mined yet is held back until its proof arrives (fund_mined_only
or -mined-only refuses it). -txid reads the mined payment and its proof
from the chain view (chain: WhatsOnChain by default, or a node) and checks
the proof against the header source.

Without either (coinbase: only on a regtest chain you run, for development
and tests), mine coinbase to the fund address through the node's
generatetoaddress, which no public network answers, and add the outputs
to the pool. Coinbase can be spent 100 blocks after it is mined, so the
first fund mines 101 or more. -rescan re-reads recent blocks for coinbase
the pool lacks.

The address prefix follows the network (main: mainnet; test and regtest:
testnet), and an address for another network than the configured one,
above all a mainnet address on a test network, is refused before anything
is mined.`

// addressNetwork is the network a base58 P2PKH address is for.
func addressNetwork(addr string) (string, error) {
	b, err := base58.Decode(addr)
	if err != nil || len(b) != 25 {
		return "", fmt.Errorf("fund address %q does not decode", addr)
	}
	switch b[0] {
	case 0x00:
		return "main", nil
	case 0x6f:
		return "test", nil
	}
	return "", fmt.Errorf("fund address %q has version byte 0x%02x", addr, b[0])
}

// checkFundAddress refuses an address for another network than the
// configured one: above all a mainnet address on a test network, which a
// chain run for testing must never be asked to pay.
func checkFundAddress(addr, network string) error {
	n, err := addressNetwork(addr)
	if err != nil {
		return err
	}
	if (n == "main") != (network == "main") {
		return usage("the fund address %s is a %s address and network is %s; refusing to mine to it", addr, n, network)
	}
	return nil
}

func cmdFund(ctx context.Context, g *global, args []string) error {
	fs := g.flagSet("fund", fundHelp)
	blocks := fs.Int("blocks", 101, "coinbase: only on a regtest chain you run (development and tests): blocks to mine to the fund address")
	batch := fs.Int("batch", bwallet.DefaultFundBatch, "coinbase: only on a regtest chain you run (development and tests): blocks per generatetoaddress call")
	rescan := fs.Bool("rescan", false, "coinbase: only on a regtest chain you run (development and tests): re-read the last -blocks blocks for coinbase the pool lacks instead of mining")
	txid := fs.String("txid", "", "import this mined payment to the fund address (mainnet or testnet: pay the fund address from your own wallet first)")
	beef := fs.String("beef", "", "import the payment to the fund address from this BEEF file, or - for stdin, as your wallet hands it over")
	minedOnly := fs.Bool("mined-only", g.cfg.FundMinedOnly, "with -beef: refuse a payment that has not mined yet (config key fund_mined_only)")
	paySats := fs.Uint64("pay", 0, "have a BRC-100 wallet pay this many satoshis to the fund address, and take the payment")
	walletURL := fs.String("wallet", "", "with -pay: the wallet that pays (default wallet_url, or the wallet holding the home's key); loopback only")
	fs.BoolVar(&g.walletAny, "wallet-any", false, "with -pay, on a home pinned to a wallet: pay from another wallet (warns)")
	if pos, err := parse(fs, args); err != nil {
		return err
	} else if len(pos) > 0 {
		return usage("fund takes no arguments")
	}
	if *walletURL != "" && *paySats == 0 {
		return usage("-wallet goes with -pay")
	}
	if *paySats != 0 {
		if *txid != "" || *beef != "" || *rescan {
			return usage("-pay, -txid, -beef and -rescan are exclusive")
		}
		return g.fundFromWallet(ctx, *walletURL, *paySats, *minedOnly)
	}
	if *txid != "" || *beef != "" {
		if *rescan || (*txid != "" && *beef != "") {
			return usage("-txid, -beef and -rescan are exclusive")
		}
		return g.importPayment(ctx, *txid, *beef, *minedOnly)
	}
	if *blocks < 1 {
		return usage("-blocks must be at least 1")
	}
	unlock, err := g.lockHome()
	if err != nil {
		return err
	}
	defer unlock()
	e, err := g.openWallet()
	if err != nil {
		return err
	}
	addr, err := e.FundAddress()
	if err != nil {
		return err
	}
	if err := checkFundAddress(addr, g.cfg.Network); err != nil {
		return err
	}
	rpc, asset, err := g.node()
	if err != nil {
		return err
	}
	tip, err := asset.BestHeader(ctx)
	if err != nil {
		return fmt.Errorf("node tip: %w", err)
	}
	fmt.Fprintf(g.stdout, "pool before: %d output(s), %d sat; node tip %d; fund address %s\n", e.Pool.Count(), e.Pool.Balance(), tip.Height, addr)
	var added int
	if *rescan {
		from := uint32(0)
		if uint32(*blocks) < tip.Height { //nolint:gosec // a flag value
			from = tip.Height - uint32(*blocks) //nolint:gosec // a flag value
		}
		added, err = bwallet.Rescan(ctx, e.Signer(), e.Pool, asset, from, tip.Height)
	} else {
		added, _, err = bwallet.FundFromCoinbase(ctx, e.Signer(), e.Pool, rpc, asset, *blocks, *batch)
	}
	if err != nil {
		return err
	}
	h := tip.Height
	if t2, err := asset.BestHeader(ctx); err == nil {
		h = t2.Height
	}
	fmt.Fprintf(g.stdout, "pool after:  %d output(s), %d sat (+%d); immature %d; node tip %d\n",
		e.Pool.Count(), e.Pool.Balance(), added, len(e.Pool.Immature(h)), h)
	return nil
}

// importPayment adds the outputs a payment pays to the fund address to
// the pool: from its BEEF (beefPath, - for stdin), checked against the
// header source with no lookup, or by txid from the chain view, its proof
// checked against the header source.
func (g *global) importPayment(ctx context.Context, txid, beefPath string, minedOnly bool) error {
	if txid != "" {
		if h, err := chainhash.NewHashFromHex(txid); err != nil || h.String() != txid {
			return usage("-txid %q is not a transaction id (64 lowercase hex characters)", termsafe.Abbrev(txid))
		}
	}
	unlock, err := g.lockHome()
	if err != nil {
		return err
	}
	defer unlock()
	e, err := g.openWallet()
	if err != nil {
		return err
	}
	fund, err := e.Signer().FundScript()
	if err != nil {
		return err
	}
	var im *bwallet.Import
	if beefPath != "" {
		beef, err := readBEEF(g, beefPath)
		if err != nil {
			return err
		}
		hc, err := g.headerClient()
		if err != nil {
			return err
		}
		im, err = bwallet.ImportBEEF(ctx, beef, fund, hc, bwallet.ImportOptions{RefuseUnmined: minedOnly})
		if err != nil {
			return g.importError(err, minedOnly)
		}
		// fund -beef looks nothing up to take the payment; with a chain
		// view configured, it still leaves out an output already spent.
		if g.cfg.Chain != "" {
			if chain, _, err := g.chain(); err == nil {
				g.dropSpent(ctx, chain, im)
			}
		}
	} else {
		chain, hc, err := g.chain()
		if err != nil {
			return err
		}
		// A payment the pool already holds, waiting for its block, is
		// taken in by recording its proof: importing it again would add
		// nothing.
		if slices.Contains(e.Pool.UnprovenTxids(), txid) {
			n, unchecked, err := g.collectHeld(ctx, e.Pool, chain, hc, txid)
			switch {
			case err != nil:
				return err
			case n > 0:
				_, _ = fmt.Fprintf(g.stdout, "payment %s mined: %d output(s) ready; pool %d output(s), %d sat\n", txid, n, e.Pool.Count(), e.Pool.Balance())
				return nil
			case len(unchecked) > 0:
				return incomplete("payment %s is held in the pool, and the chain view's proof of it does not check against the header source: it stays held; run blogs fund -txid %s again later", txid, txid)
			}
			return incomplete("payment %s is held in the pool and has no block yet: run blogs fund -txid %s again once it mines", txid, txid)
		}
		if im, err = bwallet.ImportTxid(ctx, txid, fund, chain, hc); err != nil {
			return g.importError(err, false)
		}
		g.dropSpent(ctx, chain, im)
	}
	return g.addImport(e, im)
}

// dropSpent leaves out of an import every output the chain view shows
// spent: a payment imported again after its coin was spent would put a
// coin in the pool that every later spend of it fails on. An output the
// view cannot answer for is kept.
func (g *global) dropSpent(ctx context.Context, chain nodeapi.Chain, im *bwallet.Import) {
	kept := im.Outputs[:0]
	for _, o := range im.Outputs {
		if by, err := chain.Spender(ctx, o.TxID, o.Vout); err == nil && by != "" {
			g.say("output %s is spent by %s already: not added to the pool", o.Outpoint(), by)
			im.Sats -= o.Satoshis
			continue
		}
		kept = append(kept, o)
	}
	im.Outputs = kept
}

// addImport adds an imported payment's outputs to the pool and says so.
func (g *global) addImport(e *homeWallet, im *bwallet.Import) error {
	// A coinbase output keeps its maturity.
	if im.Tx.IsCoinbase() {
		for i := range im.Outputs {
			im.Outputs[i].Coinbase = true
		}
	}
	added, err := e.Pool.Add(im.Outputs...)
	if err != nil {
		return err
	}
	// A payment imported before it mined, imported again with its proof,
	// is spendable now.
	if im.Mined && added < len(im.Outputs) {
		if n, err := e.Pool.Prove(im.Txid, im.Tx.MerklePath.Hex(), im.Height); err != nil {
			return err
		} else if n > 0 {
			g.say("%d output(s) held until mined are spendable now", n)
		}
	}
	addr, _ := e.FundAddress()
	at := fmt.Sprintf("mined at height %d", im.Height)
	if !im.Mined {
		at = "not mined yet: held until its proof arrives, which the next produce, anchor, sweep or withdraw collects"
	}
	fmt.Fprintf(g.stdout, "imported %d of %d output(s) paying %s, %d sat, %s; pool %d output(s), %d sat\n",
		added, len(im.Outputs), addr, im.Sats, at, e.Pool.Count(), e.Pool.Balance())
	if added < len(im.Outputs) {
		g.say("note: %d output(s) were in the pool already", len(im.Outputs)-added)
	}
	return nil
}

// importError words an import's refusal: a payment that is not for this
// wallet, or not mined, or whose proof does not hold, is refused (1); the
// rest are errors.
func (g *global) importError(err error, minedOnly bool) error {
	switch {
	case errors.Is(err, bwallet.ErrPaysNothing):
		e, oerr := g.openWallet()
		if oerr == nil {
			addr, _ := e.FundAddress()
			return refused("%v (the fund address is %s)", err, addr)
		}
		return refused("%v", err)
	case errors.Is(err, bwallet.ErrUnmined) && minedOnly:
		return refused("%v; fund_mined_only refuses it until it has a block", err)
	case errors.Is(err, bwallet.ErrUnmined):
		return refused("%v; import it once it has a block, or hand over its BEEF with -beef", err)
	case errors.Is(err, bwallet.ErrUnprovenParent), errors.Is(err, nodeapi.ErrProofRefused):
		return refused("%v", err)
	}
	return err
}

// readBEEF reads a payment's BEEF from a file or, for -, stdin: binary, or
// hex as wallets also print it.
func readBEEF(g *global, path string) ([]byte, error) {
	var b []byte
	var err error
	if path == "-" {
		b, err = io.ReadAll(io.LimitReader(g.stdin, maxBEEFFile+1))
	} else {
		var f *os.File
		if f, err = os.Open(path); err == nil {
			b, err = io.ReadAll(io.LimitReader(f, maxBEEFFile+1))
			f.Close()
		}
	}
	if err != nil {
		return nil, err
	}
	if len(b) > maxBEEFFile {
		return nil, usage("-beef %s: over %d bytes", path, maxBEEFFile)
	}
	if t := bytes.TrimSpace(b); len(t) > 0 && len(t)%2 == 0 {
		if raw, herr := hex.DecodeString(string(t)); herr == nil {
			return raw, nil
		}
	}
	return b, nil
}

// maxBEEFFile bounds a payment's BEEF as read, as hex; bwallet holds the
// decoded BEEF to its own bound.
const maxBEEFFile = 2 * guard.DefaultBound

const streamHelp = `usage: blogs stream new <name>
       blogs stream list

new draws the stream's 10-letter suffix uniformly at random, makes the
stream's own producer key from the home's wallet (the context key
blogs/stream/<stream>, which no one else can tie to the home's identity
key or to another stream), creates its state in the home, queues the
stream for the principal's sealed index (borg's index verbs commit it),
and prints the stream identifier <name>_<suffix>, its topic, its
producer key, and the line a host's BLOGS_STREAMS takes to admit only
this producer. <name> is 1 to 32 lowercase letters and single underscores,
starting and ending with a letter. list prints the home's streams.`

func cmdStream(ctx context.Context, g *global, args []string) error {
	fs := g.flagSet("stream", streamHelp)
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) == 0 {
		return usage("stream new <name> | stream list")
	}
	if pos[0] == "new" {
		// A new stream writes the home's state: one writer at a time.
		unlock, err := g.lockHome()
		if err != nil {
			return err
		}
		defer unlock()
	}
	e, err := g.openWallet()
	if err != nil {
		return err
	}
	switch {
	case pos[0] == "new" && len(pos) == 2:
		if err := logrec.CheckStreamName(pos[1]); err != nil {
			return usage("stream name %q: 1 to %d lowercase letters and single underscores, starting and ending with a letter", pos[1], logrec.MaxStreamName)
		}
		if names, err := state.List(g.cfg.Home); err != nil {
			return err
		} else if len(names) >= limits.MaxStreams {
			return usage("this home holds %d streams, the limit: one produce runs per home at a time, and doctor and stream list read every stream's state (docs/limits.md); give another stream its own home", len(names))
		}
		s, err := logrec.NewStream(pos[1], nil)
		if err != nil {
			return err
		}
		k, label, err := newStreamKey(ctx, e, s)
		if err != nil {
			return err
		}
		if _, err := state.CreateKeyed(g.cfg.Home, s, k.Hex(), label); err != nil {
			return err
		}
		if err := indexStream(ctx, e, g.cfg.Home, s, k); err != nil {
			g.say("stream %s: not queued for the principal's index (%v); the stream is made, and `borg index` can add it", s, err)
		}
		topic, _ := logrec.Topic(s)
		fmt.Fprintf(g.stdout, "stream   %s\ntopic    %s\nproducer %s\nhost     BLOGS_STREAMS=%s=%s\n", s, topic, k.Hex(), s, k.Hex())
		return nil
	case pos[0] == "list" && len(pos) == 1:
		names, err := state.List(g.cfg.Home)
		if err != nil {
			return err
		}
		for _, n := range names {
			st, err := state.Load(g.cfg.Home, n)
			if err != nil {
				fmt.Fprintf(g.stdout, "%s  unreadable: %v\n", n, err)
				continue
			}
			fmt.Fprintf(g.stdout, "%s  seq %d  %s\n", n, st.Seq, anchorLine(st))
		}
		return nil
	}
	return usage("stream new <name> | stream list")
}

func anchorLine(st *state.Stream) string {
	s := "no anchor yet"
	if st.Anchor != nil {
		s = fmt.Sprintf("anchored to seq %d (interval %d)", st.NextFirst-1, st.Anchor.Interval)
	}
	if st.Inflight != nil {
		s += fmt.Sprintf(", interval %d in flight", st.Inflight.Interval)
	}
	if n := len(st.Unanchored); n > 0 {
		s += fmt.Sprintf(", %d unanchored", n)
	}
	return s
}

const doctorHelp = `usage: blogs doctor

Report the home (identity, pool, streams and their state), the chain view,
the fee policy, and whether the configured node, header source,
broadcaster and hosts answer. Reads only: it publishes nothing and spends
nothing.`

func cmdDoctor(ctx context.Context, g *global, args []string) error {
	fs := g.flagSet("doctor", doctorHelp)
	if pos, err := parse(fs, args); err != nil {
		return err
	} else if len(pos) > 0 {
		return usage("doctor takes no arguments")
	}
	out := g.stdout
	fmt.Fprintf(out, "home        %s\n", g.cfg.Home)
	fmt.Fprintf(out, "network     %s\n", g.cfg.Network)
	var tip uint32
	if g.cfg.Asset != "" {
		if h, err := (&nodeapi.Asset{Base: g.cfg.Asset}).BestHeader(ctx); err != nil {
			fmt.Fprintf(out, "node        %s: %v\n", g.cfg.Asset, err)
		} else {
			tip = h.Height
			fmt.Fprintf(out, "node        %s tip %d\n", g.cfg.Asset, h.Height)
		}
	} else {
		fmt.Fprintln(out, "node        none (none is needed: the chain view, header source and broadcaster serve a producer)")
	}
	// The header source's tip, asked once: maturity is judged at it when
	// no node is configured.
	headersLine := "headers     NOT CONFIGURED (nothing can be verified)"
	if g.cfg.HeaderURL != "" {
		if hc, err := g.headerClient(); err == nil {
			if n, err := hc.CurrentHeight(ctx); err != nil {
				headersLine = fmt.Sprintf("headers     %s: %v", g.cfg.HeaderURL, err)
			} else {
				if tip == 0 {
					tip = n
				}
				headersLine = fmt.Sprintf("headers     %s tip %d", g.cfg.HeaderURL, n)
			}
		}
	}
	if g.cfg.Chain == "" {
		fmt.Fprintln(out, "chain       NOT CONFIGURED: fund -txid, produce, verify-interval, archive and backfill need a chain view (set chain)")
	} else {
		fmt.Fprintf(out, "chain       %s\n", g.cfg.Chain)
	}
	if e, err := g.openWallet(); err != nil {
		fmt.Fprintf(out, "identity    absent (%v)\n", err)
	} else {
		fmt.Fprintf(out, "identity    %s\n", e.Signer().IdentityHex())
		if e.Wire != "" {
			fmt.Fprintf(out, "wallet      wire:%s (holds the identity key)\n", e.Wire)
		}
		if u := g.cfg.PayURL(); u != "" {
			fmt.Fprintf(out, "pays from   %s (fund -pay, withdraw)\n", u)
		}
		if ws, err := withdrawals(g.cfg.Home); err != nil {
			fmt.Fprintf(out, "withdrawals unreadable: %v\n", err)
		} else {
			for _, n := range ws {
				switch {
				case n.Refused != "":
				case !n.Sent:
					fmt.Fprintf(out, "withdrawal  %s recorded and NOT SENT; the next withdraw -yes sends it\n", n.Txid)
				case !n.Delivered:
					fmt.Fprintf(out, "withdrawal  %s sent and not taken by the wallet; blogs withdraw -redeliver %s\n", n.Txid, n.Txid)
				}
			}
		}
		fmt.Fprintf(out, "pool        %d output(s), %d sat", e.Pool.Count(), e.Pool.Balance())
		if tip > 0 {
			fmt.Fprintf(out, ", %d immature", len(e.Pool.Immature(tip)))
		}
		if n := len(e.Pool.UnprovenTxids()); n > 0 {
			fmt.Fprintf(out, ", change from %d transaction(s) held until mined", n)
		}
		fmt.Fprintln(out)
		names, err := state.List(g.cfg.Home)
		if err != nil {
			fmt.Fprintf(out, "streams     unreadable: %v\n", err)
		}
		for _, n := range names {
			st, err := state.Load(g.cfg.Home, n)
			if err != nil {
				fmt.Fprintf(out, "stream      %s UNREADABLE: %v\n", n, err)
				continue
			}
			fmt.Fprintf(out, "stream      %s seq %d, %s\n", n, st.Seq, anchorLine(st))
			if st.Label != "" {
				fmt.Fprintf(out, "            producer %s (its own key, %s)\n", st.Identity, st.Label)
			} else {
				fmt.Fprintf(out, "            producer %s (the home's identity key)\n", st.Identity)
			}
			if st.Pending != "" {
				fmt.Fprintf(out, "            seq %d persisted and not confirmed published; the next produce or anchor publishes it\n", st.Seq)
			}
			if st.Tree != nil {
				fmt.Fprintf(out, "            batch tree %s %d of %d left\n", st.Tree.Txid, st.Tree.Remaining(), st.Tree.Count)
			}
			if st.AnchorTree != nil {
				fmt.Fprintf(out, "            anchor tree %s %d of %d left\n", st.AnchorTree.Txid, st.AnchorTree.Remaining(), st.AnchorTree.Count)
			}
			for _, p := range st.PendingTrees {
				if st.MintedAhead(p.Tree.Txid) {
					fmt.Fprintf(out, "            %s tree %s minted ahead; the next produce, anchor or sweep holds it for the switch\n", p.Kind, p.Tree.Txid)
					continue
				}
				fmt.Fprintf(out, "            %s tree %s signed for coin %s and not adopted; the next produce, anchor or sweep asks the chain view what became of it\n", p.Kind, p.Tree.Txid, p.Coin.Outpoint())
			}
			for _, id := range st.Unpublished {
				fmt.Fprintf(out, "            tree %s adopted and not confirmed published; the next produce, anchor or sweep publishes it\n", id)
			}
			for _, sw := range st.Sweeps {
				switch {
				case sw.Failed != "":
					verb := "retracts"
					if sw.Kind == state.SweepRetire {
						verb = "retires"
					}
					fmt.Fprintf(out, "            sweep %s (%s) FAILED: %s; it %s nothing\n", sw.Txid, sw.Kind, termsafe.Text(sw.Failed), verb)
				case sw.InFlight():
					fmt.Fprintf(out, "            sweep %s (%s) in flight; the next sweep finishes it\n", sw.Txid, sw.Kind)
				}
			}
			if st.Tail != nil {
				fmt.Fprintf(out, "            following %s at offset %d\n", st.Tail.Path, st.Tail.Offset)
			}
		}
	}
	fmt.Fprintln(out, headersLine)
	var arcade *publish.Arcade
	if g.cfg.Settle != "" {
		_, arcade, _ = publish.ParseSettler(g.cfg.Settle, publish.SettleOptions{Key: g.cfg.ArcadeKey})
	}
	if f, from, err := g.fees(ctx, arcade); err != nil {
		fmt.Fprintf(out, "fees        %v\n", err)
	} else if from != "" {
		fmt.Fprintf(out, "fees        %s sat/bytes, floor %d, arc: %s\n", f.Rate, f.Floor, from)
	} else {
		fmt.Fprintf(out, "fees        %s sat/bytes, floor %d, static\n", f.Rate, f.Floor)
	}
	switch {
	case g.cfg.Mode == config.ModeUnicast:
		need, err := config.Need(g.cfg.Quorum, len(g.cfg.Hosts))
		if err != nil {
			fmt.Fprintf(out, "mode        unicast: %v\n", err)
		} else {
			fmt.Fprintf(out, "mode        unicast: every object to each of %d host(s), published once %d take it (quorum %s)\n", len(g.cfg.Hosts), need, g.cfg.Quorum)
		}
		if g.cfg.Facade != "" {
			fmt.Fprintf(out, "facade      %s IGNORED: mode unicast submits to hosts, and produce refuses a facade\n", g.cfg.Facade)
		}
	case g.cfg.Facade != "":
		fmt.Fprintf(out, "mode        plane\n")
		fmt.Fprintf(out, "facade      %s\n", g.cfg.Facade)
	default:
		fmt.Fprintf(out, "mode        plane\n")
		fmt.Fprintln(out, "facade      not configured")
	}
	if g.cfg.Settle == "" {
		fmt.Fprintln(out, "settle      not configured")
	} else if _, a, err := publish.ParseSettler(g.cfg.Settle, publish.SettleOptions{Key: g.cfg.ArcadeKey}); err != nil {
		fmt.Fprintf(out, "settle      %s: %v\n", g.cfg.Settle, err)
	} else if a != nil {
		if err := a.Ping(ctx); err != nil {
			fmt.Fprintf(out, "settle      %s (%s): %v\n", g.cfg.Settle, a.Base, err)
		} else {
			fmt.Fprintf(out, "settle      %s (%s) answering\n", g.cfg.Settle, a.Base)
		}
	} else {
		fmt.Fprintf(out, "settle      %s\n", g.cfg.Settle)
	}
	for _, h := range g.cfg.Hosts {
		fmt.Fprintf(out, "host        %s %s\n", h, ping(ctx, h, g.cfg.Timeout))
	}
	return nil
}

// ping asks a host a question no stream answers, which a live ls_log
// refuses with an error: the host is up and runs the service.
func ping(ctx context.Context, base string, timeout time.Duration) string {
	c := readerFor(nil, []string{base}, timeout)
	_, err := c.Ask(ctx, base, pingQuery)
	// The question is out of range, so a live ls_log refuses it (4xx): that
	// is the answer expected. A 5xx is a host that is up and failing.
	if err == nil || strings.Contains(err.Error(), "status 4") {
		return "answering"
	}
	if strings.Contains(err.Error(), "status 5") {
		return "answering with an ERROR (" + firstLine(err.Error()) + ")"
	}
	return "NOT ANSWERING: " + firstLine(err.Error())
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(s, "\n")
	if len(s) > 160 {
		s = s[:160] + "..."
	}
	return s
}
