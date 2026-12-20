package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/bsv-blockchain/go-sdk/chainhash"
	ec "github.com/bsv-blockchain/go-sdk/primitives/ec"
	"github.com/bsv-blockchain/go-sdk/script"
	"github.com/bsv-blockchain/go-sdk/transaction"
	"github.com/bsv-blockchain/go-sdk/transaction/template/p2pkh"
	"github.com/bsv-blockchain/go-sdk/wallet"

	"github.com/lightwebinc/bcommon/bwallet"
	"github.com/lightwebinc/bcommon/guard"
	"github.com/lightwebinc/bcommon/wirewallet"

	"github.com/lightwebinc/blogs/internal/produce"
	"github.com/lightwebinc/blogs/internal/testchain"
)

// payer is a BRC-100 wallet for the tests: its createAction pays the one
// output asked for from a matured coinbase of its own key, signed and
// unmined, and answers the Atomic BEEF with the proven parent. refuse makes
// it answer an error instead; astray pays its own key instead; short pays
// that many satoshis less than asked.
type payer struct {
	wallet.Interface
	chain  *testchain.Chain
	key    *ec.PrivateKey
	coins  []string
	refuse error
	astray bool
	short  uint64
	last   string
}

func (p *payer) GetPublicKey(_ context.Context, args wallet.GetPublicKeyArgs, _ string) (*wallet.GetPublicKeyResult, error) {
	if !args.IdentityKey {
		return nil, errors.New("payer: identity key only")
	}
	return &wallet.GetPublicKeyResult{PublicKey: p.key.PubKey()}, nil
}

func newPayer(t *testing.T, c *testchain.Chain) *payer {
	t.Helper()
	k, err := ec.NewPrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	a, err := script.NewAddressFromPublicKey(k.PubKey(), false)
	if err != nil {
		t.Fatal(err)
	}
	before := map[string]bool{}
	for _, id := range c.Txids() {
		before[id] = true
	}
	if _, err := c.Generate(4, a.AddressString); err != nil {
		t.Fatal(err)
	}
	coins := newTxids(c, before)
	if _, err := c.Generate(testchain.Maturity, "mfWxJ45yp2SFn7UciZyNpvDKrzbhyfKrY8"); err != nil {
		t.Fatal(err)
	}
	return &payer{chain: c, key: k, coins: coins}
}

func (p *payer) CreateAction(_ context.Context, args wallet.CreateActionArgs, _ string) (*wallet.CreateActionResult, error) {
	if p.refuse != nil {
		return nil, p.refuse
	}
	if len(args.Outputs) != 1 || len(p.coins) == 0 {
		return nil, errors.New("payer: one output, while coin lasts")
	}
	src := p.chain.Tx(p.coins[0])
	p.coins = p.coins[1:]
	mp, _, ok := p.chain.Proof(src.TxID().String())
	if !ok {
		return nil, errors.New("payer: no proof for its coin")
	}
	src.MerklePath = mp
	unlock, err := p2pkh.Unlock(p.key, nil)
	if err != nil {
		return nil, err
	}
	tx := transaction.NewTransaction()
	tx.AddInputFromTx(src, 0, unlock)
	o := args.Outputs[0]
	a, _ := script.NewAddressFromPublicKey(p.key.PubKey(), false)
	back, _ := p2pkh.Lock(a)
	to := script.NewFromBytes(o.LockingScript)
	if p.astray {
		to = back
	}
	tx.AddOutput(&transaction.TransactionOutput{Satoshis: o.Satoshis - p.short, LockingScript: to})
	tx.AddOutput(&transaction.TransactionOutput{Satoshis: src.Outputs[0].Satoshis - o.Satoshis - 1000, LockingScript: back})
	if err := tx.Sign(); err != nil {
		return nil, err
	}
	if err := p.chain.Send(tx); err != nil {
		return nil, err
	}
	beef, err := tx.AtomicBEEF(false)
	if err != nil {
		return nil, err
	}
	p.last = tx.TxID().String()
	h, _ := chainhash.NewHashFromHex(p.last)
	return &wallet.CreateActionResult{Txid: *h, Tx: beef}, nil
}

// taker is a BRC-100 wallet that takes payments to its identity key: its
// internalizeAction checks, with the SDK's own derivation, that the output
// pays the BRC-29 key of the remittance, and keeps what it took.
type taker struct {
	wallet.Interface
	id     *ec.PrivateKey
	took   []uint64
	refuse error
}

func newTaker(t *testing.T) *taker {
	t.Helper()
	k, err := ec.NewPrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	return &taker{id: k}
}

func (w *taker) GetPublicKey(_ context.Context, args wallet.GetPublicKeyArgs, _ string) (*wallet.GetPublicKeyResult, error) {
	if !args.IdentityKey {
		return nil, errors.New("taker: identity key only")
	}
	return &wallet.GetPublicKeyResult{PublicKey: w.id.PubKey()}, nil
}

func (w *taker) InternalizeAction(ctx context.Context, args wallet.InternalizeActionArgs, _ string) (*wallet.InternalizeActionResult, error) {
	if w.refuse != nil {
		return nil, w.refuse
	}
	_, tx, _, err := guard.ParseBEEF(args.Tx, guard.DefaultBound)
	if err != nil || tx == nil || len(args.Outputs) != 1 || args.Outputs[0].PaymentRemittance == nil {
		return nil, errors.New("taker: one BRC-29 output in an Atomic BEEF")
	}
	o, r := args.Outputs[0], args.Outputs[0].PaymentRemittance
	sdk, err := wallet.NewWallet(w.id)
	if err != nil {
		return nil, err
	}
	forSelf := true
	keyID := bwallet.PaymentKeyID(base64.StdEncoding.EncodeToString(r.DerivationPrefix), base64.StdEncoding.EncodeToString(r.DerivationSuffix))
	pub, err := sdk.GetPublicKey(ctx, wallet.GetPublicKeyArgs{EncryptionArgs: wallet.EncryptionArgs{ProtocolID: bwallet.PaymentProtocol, KeyID: keyID,
		Counterparty: wallet.Counterparty{Type: wallet.CounterpartyTypeOther, Counterparty: r.SenderIdentityKey}}, ForSelf: &forSelf}, "")
	if err != nil {
		return nil, err
	}
	a, _ := script.NewAddressFromPublicKey(pub.PublicKey, false)
	want, _ := p2pkh.Lock(a)
	if int(o.OutputIndex) >= len(tx.Outputs) || !tx.Outputs[o.OutputIndex].LockingScript.Equals(want) {
		return nil, errors.New("taker: the output does not pay this wallet's key")
	}
	w.took = append(w.took, tx.Outputs[o.OutputIndex].Satoshis)
	return &wallet.InternalizeActionResult{Accepted: true}, nil
}

// usePayer makes every paying wallet w for the test, and records the URLs
// opened.
func usePayer(t *testing.T, w wallet.Interface) *[]string {
	t.Helper()
	old := openPayer
	var opened []string
	openPayer = func(_, url string) (wallet.Interface, error) { opened = append(opened, url); return w, nil }
	t.Cleanup(func() { openPayer = old })
	return &opened
}

const payURL = "json+http://127.0.0.1:3321"

var poolLine = regexp.MustCompile(`(?m)^pool +(\d+) output\(s\), (\d+) sat`)

// fund -pay: the wallet pays the fund address and the payment is taken, held
// until it mines; the flag rules hold; a payment that pays someone else is
// refused; one the wallet refuses spends nothing.
func TestFundPayFromWallet(t *testing.T) {
	h := newHarness(t)
	h.must("", "init")
	w := newPayer(t, h.chain)
	opened := usePayer(t, w)

	h.want(h.run("", "fund", "-wallet", payURL), exitUsage, "-wallet goes with -pay")
	h.want(h.run("", "fund", "-pay", "5000", "-txid", strings.Repeat("0", 64)), exitUsage, "exclusive")
	h.want(h.run("", "fund", "-pay", "5000"), exitUsage, "needs a wallet")
	h.want(h.run("", "fund", "-pay", "5000", "-wallet", "json+http://192.0.2.1:3321"), exitUsage, "loopback")

	h.chain.SetHold(true)
	r := h.must("", "fund", "-pay", "200000", "-wallet", payURL)
	if !strings.Contains(r.stdout, "imported 1 of 1 output(s)") || !strings.Contains(r.stdout, "not mined yet") || len(*opened) != 1 || (*opened)[0] != payURL {
		t.Fatalf("fund -pay:\n%s\n%s (opened %v)", r.stdout, r.stderr, *opened)
	}
	if d := h.must("", "doctor").stdout; !strings.Contains(d, "1 output(s), 200000 sat") || !strings.Contains(d, "held until mined") {
		t.Fatalf("doctor after fund -pay:\n%s", d)
	}
	h.chain.Mine()
	h.chain.SetHold(false)

	// wallet_url stands in for -wallet.
	h.env["BLOGS_WALLET_URL"] = payURL
	if r := h.must("", "fund", "-pay", "100000"); !strings.Contains(r.stdout, "imported 1 of 1 output(s)") {
		t.Fatalf("fund -pay with wallet_url:\n%s\n%s", r.stdout, r.stderr)
	}
	w.refuse = errors.New("the user said no")
	h.want(h.run("", "fund", "-pay", "100000"), exitUsage, "the user said no")
	w.refuse, w.astray = nil, true
	h.want(h.run("", "fund", "-pay", "100000"), exitRefused, "pays nothing to the fund address")
	// Another amount is taken as it was paid, said, and fails the run.
	w.astray, w.short = false, 1000
	r = h.run("", "fund", "-pay", "100000")
	h.want(r, exitRefused, "not the 100000 asked for")
	if !strings.Contains(r.stderr, "WARNING") || !strings.Contains(r.stdout, "imported 1 of 1 output(s)") {
		t.Fatalf("a short payment is not taken and warned:\n%s\n%s", r.stdout, r.stderr)
	}
}

// withdraw: a preview spends nothing; -sats pays that much to the wallet's
// BRC-29 key and keeps the change; a hand-over the wallet refuses is
// redelivered from the record, and only to that wallet; everything left
// goes with no -sats; a destination of the caller's choosing is refused.
func TestWithdrawToTheWallet(t *testing.T) {
	h := newHarness(t)
	h.producer()
	w := newTaker(t)
	usePayer(t, w)
	pool := func() (string, string) {
		m := poolLine.FindStringSubmatch(h.must("", "doctor").stdout)
		if m == nil {
			t.Fatal("doctor printed no pool")
		}
		return m[1], m[2]
	}
	n0, s0 := pool()

	h.want(h.run("", "withdraw", "-wallet", payURL, "mfWxJ45yp2SFn7UciZyNpvDKrzbhyfKrY8"), exitUsage, "flags only")
	h.want(h.run("", "withdraw", "-yes"), exitUsage, "needs a wallet")
	h.want(h.run("", "withdraw", "-wallet", "json+http://192.0.2.1:3321", "-yes"), exitUsage, "loopback")
	h.want(h.run("", "withdraw", "-wallet", payURL, "-redeliver", strings.Repeat("ab", 32), "-yes"), exitUsage, "spends nothing new")
	h.want(h.run("", "withdraw", "-wallet", payURL, "-sats", "1", "-yes"), exitUsage, "dust")
	r := h.must("", "withdraw", "-wallet", payURL, "-sats", "5000")
	if n, s := pool(); !strings.Contains(r.stdout, "would pay 5000 satoshis") || !strings.Contains(r.stdout, "nothing was spent") || n != n0 || s != s0 || len(w.took) != 0 {
		t.Fatalf("a preview:\n%s", r.stdout)
	}

	// Paid on chain, and the wallet refuses the hand-over: nothing is lost.
	w.refuse = errors.New("taker: busy")
	r = h.run("", "withdraw", "-wallet", payURL, "-sats", "5000", "-yes")
	m := regexp.MustCompile(`withdraw -redeliver ([0-9a-f]{64})`).FindStringSubmatch(r.stderr)
	if r.code != exitIncomplete || m == nil {
		t.Fatalf("a hand-over the wallet refused: exit %d\n%s%s", r.code, r.stdout, r.stderr)
	}
	txid := m[1]
	if h.chain.Tx(txid) == nil {
		t.Fatalf("withdrawal %s was not sent", txid)
	}
	if d := h.must("", "doctor").stdout; !strings.Contains(d, "withdrawal  "+txid+" sent and not taken") {
		t.Fatalf("doctor:\n%s", d)
	}
	w.refuse = nil
	other := newTaker(t)
	usePayer(t, other)
	h.want(h.run("", "withdraw", "-wallet", payURL, "-redeliver", txid), exitUsage, "hand it to that wallet")
	usePayer(t, w)
	if r := h.must("", "withdraw", "-wallet", payURL, "-redeliver", txid); !strings.Contains(r.stdout, "the wallet took withdrawal "+txid) || len(w.took) != 1 || w.took[0] != 5000 {
		t.Fatalf("redeliver:\n%s (took %v)", r.stdout, w.took)
	}
	h.want(h.run("", "withdraw", "-wallet", payURL, "-redeliver", strings.Repeat("cd", 32)), exitUsage, "recorded no withdrawal")

	// The change mines; then everything free goes.
	h.chain.Mine()
	h.must("", "fund", "-txid", txid)
	r = h.must("", "withdraw", "-wallet", payURL, "-yes")
	if !strings.Contains(r.stdout, "the wallet took withdrawal") || len(w.took) != 2 || w.took[1] < 5000000000 {
		t.Fatalf("withdraw everything:\n%s\n%s (took %v)", r.stdout, r.stderr, w.took)
	}

	// A home with only coinbase not yet mature has nothing free.
	h2 := newHarness(t)
	h2.must("", "init")
	h2.want(h2.run("", "withdraw", "-wallet", payURL, "-yes"), exitRefused, "no free coin")
	h2.must("", "fund", "-blocks", "1")
	h2.want(h2.run("", "withdraw", "-wallet", payURL, "-yes"), exitRefused, "no free coin")
	if len(w.took) < 2 {
		t.Fatalf("took %v", w.took)
	}
}

// A withdrawal a run recorded and stopped before sending is sent by the
// next withdraw -yes; one whose coin went elsewhere meanwhile is refused,
// and nothing is paid.
func TestWithdrawAStoppedRun(t *testing.T) {
	h := newHarness(t)
	h.producer()
	w := newTaker(t)
	usePayer(t, w)
	stop := func(args ...string) {
		t.Helper()
		testKill = func(string) { panic("stopped") }
		defer func() {
			testKill = nil
			if recover() == nil {
				t.Fatal("the run was not stopped")
			}
		}()
		h.run("", args...)
	}
	recorded := func() *withdrawal {
		t.Helper()
		all, err := withdrawals(h.home)
		if err != nil || len(all) == 0 {
			t.Fatalf("withdrawals: %v %v", all, err)
		}
		return all[len(all)-1]
	}

	stop("withdraw", "-wallet", payURL, "-sats", "7000", "-yes")
	n := recorded()
	if n.Sent || h.chain.Tx(n.Txid) != nil {
		t.Fatalf("stopped before sending, and sent: %+v", n)
	}
	// A stop between the record and taking its coins out of the pool
	// leaves them there: no preview counts them, and the next command
	// that locks the home takes them out.
	pool, err := bwallet.OpenPool(h.home, produce.Profile)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range n.Coins {
		if err := pool.Return(c); err != nil {
			t.Fatal(err)
		}
	}
	named, err := spokenFor(h.home)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range n.Coins {
		if !named[c.Outpoint()] {
			t.Fatalf("coin %s of an unsent withdrawal is free to withdraw", c.Outpoint())
		}
	}
	h.must("", "withdraw", "-wallet", payURL)
	if pool, err = bwallet.OpenPool(h.home, produce.Profile); err != nil {
		t.Fatal(err)
	}
	for _, o := range pool.Outputs() {
		for _, c := range n.Coins {
			if o.Outpoint() == c.Outpoint() {
				t.Fatalf("coin %s of an unsent withdrawal is back in the pool", c.Outpoint())
			}
		}
	}
	if d := h.must("", "doctor").stdout; !strings.Contains(d, "recorded and NOT SENT") {
		t.Fatalf("doctor:\n%s", d)
	}
	r := h.must("", "withdraw", "-wallet", payURL, "-sats", "6000", "-yes")
	if !strings.Contains(r.stderr, "withdrawal "+n.Txid+" was recorded and not sent: sending it") || h.chain.Tx(n.Txid) == nil {
		t.Fatalf("the next run:\n%s\n%s", r.stdout, r.stderr)
	}
	h.must("", "withdraw", "-wallet", payURL, "-redeliver", n.Txid)
	if len(w.took) != 2 {
		t.Fatalf("took %v", w.took)
	}

	// Recorded, stopped, and its coin spent by another transaction.
	if _, err := h.chain.Generate(3, "mfWxJ45yp2SFn7UciZyNpvDKrzbhyfKrY8"); err != nil {
		t.Fatal(err)
	}
	stop("withdraw", "-wallet", payURL, "-sats", "8000", "-yes")
	n = recorded()
	for _, c := range n.Coins {
		h.chain.SpendElsewhere(c.TxID, c.Vout, strings.Repeat("ef", 32))
	}
	h.want(h.run("", "withdraw", "-wallet", payURL, "-redeliver", n.Txid), exitRefused, "refused by the network")
	if n2, _ := readWithdrawal(h.home, n.Txid); n2.Refused == "" || n2.Sent {
		t.Fatalf("record after the refusal: %+v", n2)
	}
	h.want(h.run("", "withdraw", "-wallet", payURL, "-redeliver", n.Txid), exitRefused, "never mines")
}

// A home on a wallet of its own (wallet = wire:<URL>): no key is written,
// the wallet's identity is pinned, produce signs fees through the wallet
// and records with the stream's context key, and another wallet is
// refused. The produce rate on both homes is logged.
func TestWireHomeProduces(t *testing.T) {
	e, err := bwallet.Create(t.TempDir(), produce.Profile)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(wirewallet.Serve(e))
	t.Cleanup(srv.Close)

	h := newHarness(t)
	h.env["BLOGS_WALLET"] = "wire:" + srv.URL
	r := h.must("", "init")
	if !strings.Contains(r.stdout, "around the identity key of the wallet at "+srv.URL) || !strings.Contains(r.stdout, e.Signer().IdentityHex()) {
		t.Fatalf("init:\n%s", r.stdout)
	}
	if _, err := os.Stat(filepath.Join(h.home, "identity.json")); err == nil {
		t.Fatal("a wire home wrote a key")
	}
	var pin walletPin
	if b, err := os.ReadFile(filepath.Join(h.home, keyholderFile)); err != nil || json.Unmarshal(b, &pin) != nil || pin.Identity != e.Signer().IdentityHex() {
		t.Fatalf("the pin: %+v %v", pin, err)
	}
	h.must("", "fund", "-blocks", "102")
	stream, producer := h.streamNew("app")
	if d := h.must("", "doctor").stdout; !strings.Contains(d, "wallet      wire:"+srv.URL) {
		t.Fatalf("doctor:\n%s", d)
	}
	const lines = 400
	start := time.Now()
	h.produce(linesOf(0, lines), stream)
	wire := time.Since(start)
	h.must("", "read", stream, producer)

	// withdraw pays only the pinned wallet, unless -wallet-any.
	usePayer(t, newTaker(t))
	h.want(h.run("", "withdraw", "-wallet", payURL), exitRefused, "pass -wallet-any")
	h.want(h.run("", "withdraw", "-wallet", payURL, "-wallet-any"), exitOK, "WARNING: -wallet-any")

	// The same on an embedded home.
	h2 := newHarness(t)
	s2, _ := h2.producer()
	start = time.Now()
	h2.produce(linesOf(0, lines), s2)
	t.Logf("produce %d lines: wire home %s, embedded home %s", lines, wire, time.Since(start))

	// An embedded home is not opened as a wire home, nor the reverse, and
	// another wallet is refused.
	h2.env["BLOGS_WALLET"] = "wire:" + srv.URL
	h2.want(h2.run("", "doctor"), exitOK, "identity    absent")
	other, err := bwallet.Create(t.TempDir(), produce.Profile)
	if err != nil {
		t.Fatal(err)
	}
	srv2 := httptest.NewServer(wirewallet.Serve(other))
	t.Cleanup(srv2.Close)
	h.env["BLOGS_WALLET"] = "wire:" + srv2.URL
	h.want(h.run("", "stream", "list"), exitRefused, "it is not this home's wallet")
	delete(h.env, "BLOGS_WALLET")
	h.want(h.run("", "stream", "list"), exitUsage, "keeps its key in a wallet of its own")
	h.env["BLOGS_WALLET"] = "wire:http://192.0.2.1:3321"
	h.want(h.run("", "doctor"), exitUsage, "loopback")
}

// A wire home's producer asks its wallet for the identity key before each
// batch and anchor, and stops on another one; an embedded home asks
// nothing.
func TestRecheckHoldsThePin(t *testing.T) {
	a, err := bwallet.Create(t.TempDir(), produce.Profile)
	if err != nil {
		t.Fatal(err)
	}
	b, err := bwallet.Create(t.TempDir(), produce.Profile)
	if err != nil {
		t.Fatal(err)
	}
	s := a.Signer()
	w := &homeWallet{signer: s, Wire: "http://127.0.0.1:3321"}
	check := w.recheck(time.Second)
	if err := check(context.Background()); err != nil {
		t.Fatal(err)
	}
	s.Interface = b.Signer().Interface
	if err := check(context.Background()); err == nil || !strings.Contains(err.Error(), "now answers identity key") {
		t.Fatalf("another identity: %v", err)
	}
	if (&homeWallet{signer: s}).recheck(time.Second) != nil {
		t.Fatal("an embedded home rechecks")
	}
}

// R202, R205: a payment held until it mines becomes free coin for withdraw
// with no produce between, and fund -txid on the held payment takes it in
// once it mines; fund -pay names its txid; a one-coin withdrawal pays the
// rate, not the old 100 satoshi floor.
func TestHeldPaymentWithdrawn(t *testing.T) {
	h := newHarness(t)
	h.must("", "init")
	w := newPayer(t, h.chain)
	usePayer(t, w)
	payTxid := regexp.MustCompile(`paid by the wallet at \S+ in ([0-9a-f]{64})`)

	h.chain.SetHold(true)
	r := h.must("", "fund", "-pay", "200000", "-wallet", payURL)
	m := payTxid.FindStringSubmatch(r.stdout + r.stderr)
	if !strings.Contains(r.stdout, "not mined yet") || m == nil {
		t.Fatalf("fund -pay:\n%s\n%s", r.stdout, r.stderr)
	}
	h.want(h.run("", "fund", "-txid", m[1]), exitIncomplete, "no block yet")
	h.chain.Mine()
	h.chain.SetHold(false)

	tk := newTaker(t)
	usePayer(t, tk)
	r = h.must("", "withdraw", "-wallet", payURL, "-yes")
	if !strings.Contains(r.stdout, "the wallet took withdrawal") || !strings.Contains(r.stderr, "coin(s) ready") || len(tk.took) != 1 {
		t.Fatalf("withdraw after the payment mined:\n%s\n%s (took %v)", r.stdout, r.stderr, tk.took)
	}
	// One input, one output: about 191 bytes at 100 sat/1000 bytes.
	if fee := 200000 - tk.took[0]; fee != 20 {
		t.Fatalf("a one-coin withdrawal paid a fee of %d, not 20", fee)
	}

	// fund -txid on a payment the pool holds takes it in once it mines.
	usePayer(t, w)
	h.chain.SetHold(true)
	r = h.must("", "fund", "-pay", "50000", "-wallet", payURL)
	m = payTxid.FindStringSubmatch(r.stdout + r.stderr)
	if m == nil {
		t.Fatalf("fund -pay printed no txid:\n%s\n%s", r.stdout, r.stderr)
	}
	h.chain.Mine()
	h.chain.SetHold(false)
	if r := h.must("", "fund", "-txid", m[1]); !strings.Contains(r.stdout, "mined: 1 output(s) ready") {
		t.Fatalf("fund -txid on the held payment:\n%s\n%s", r.stdout, r.stderr)
	}
	if d := h.must("", "doctor").stdout; strings.Contains(d, "held until mined") {
		t.Fatalf("doctor after fund -txid:\n%s", d)
	}
}

// A held payment whose chain-view proof does not check against the header
// source stays held: withdraw finds no free coin, and fund -txid says the
// proof does not check, not that there is no block. Once the chain view
// answers a proof that checks, the coin is free.
func TestHeldPaymentBadProof(t *testing.T) {
	h := newHarness(t)
	h.must("", "init")
	w := newPayer(t, h.chain)
	usePayer(t, w)
	payTxid := regexp.MustCompile(`paid by the wallet at \S+ in ([0-9a-f]{64})`)

	h.chain.SetHold(true)
	r := h.must("", "fund", "-pay", "200000", "-wallet", payURL)
	m := payTxid.FindStringSubmatch(r.stdout + r.stderr)
	if m == nil {
		t.Fatalf("fund -pay:\n%s\n%s", r.stdout, r.stderr)
	}
	h.mu.Lock()
	h.badProof = map[string]bool{m[1]: true}
	h.mu.Unlock()
	h.chain.Mine()
	h.chain.SetHold(false)

	tk := newTaker(t)
	usePayer(t, tk)
	r = h.run("", "withdraw", "-wallet", payURL, "-yes")
	h.want(r, exitRefused, "no free coin")
	if !strings.Contains(r.stderr, "does not check against the header source") || len(tk.took) != 0 {
		t.Fatalf("withdraw on a bad proof:\n%s (took %v)", r.stderr, tk.took)
	}
	h.want(h.run("", "fund", "-txid", m[1]), exitIncomplete, "does not check against the header source")
	if d := h.must("", "doctor").stdout; !strings.Contains(d, "held until mined") {
		t.Fatalf("doctor with a bad proof:\n%s", d)
	}
	h.mu.Lock()
	h.badProof = nil
	h.mu.Unlock()
	if r := h.must("", "withdraw", "-wallet", payURL, "-yes"); !strings.Contains(r.stdout, "the wallet took withdrawal") || len(tk.took) != 1 {
		t.Fatalf("withdraw once the proof checks:\n%s\n%s (took %v)", r.stdout, r.stderr, tk.took)
	}
}

// An operator's fee_floor stands for a withdrawal; a -sats near the top of
// uint64 is refused, not wrapped into a small sum that passes.
func TestWithdrawFloorAndHugeSats(t *testing.T) {
	h := newHarness(t)
	h.must("", "init")
	w := newPayer(t, h.chain)
	usePayer(t, w)
	h.must("", "fund", "-pay", "200000", "-wallet", payURL)
	h.chain.Mine()

	tk := newTaker(t)
	usePayer(t, tk)
	h.want(h.run("", "withdraw", "-wallet", payURL, "-sats", "18446744073709551600", "-yes"), exitRefused, "cannot pay")
	h.want(h.run("", "withdraw", "-wallet", payURL, "-sats", "18446744073709551600"), exitRefused, "cannot pay")
	if len(tk.took) != 0 {
		t.Fatalf("a refused withdrawal paid: %v", tk.took)
	}
	h.env["BLOGS_FEE_FLOOR"] = "100"
	if r := h.must("", "withdraw", "-wallet", payURL, "-yes"); !strings.Contains(r.stdout, "the wallet took withdrawal") || len(tk.took) != 1 {
		t.Fatalf("withdraw:\n%s\n%s (took %v)", r.stdout, r.stderr, tk.took)
	}
	if fee := 200000 - tk.took[0]; fee < 100 {
		t.Fatalf("fee_floor 100 and a withdrawal paid a fee of %d", fee)
	}
}
