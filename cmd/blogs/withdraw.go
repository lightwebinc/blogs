package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/bsv-blockchain/go-sdk/script"
	"github.com/bsv-blockchain/go-sdk/transaction"
	"github.com/bsv-blockchain/go-sdk/wallet"

	"github.com/lightwebinc/bcommon/bwallet"
	"github.com/lightwebinc/bcommon/chainview"
	"github.com/lightwebinc/bcommon/guard"
	"github.com/lightwebinc/bcommon/mint"
	"github.com/lightwebinc/bcommon/nodeapi"
	"github.com/lightwebinc/bcommon/publish"
	"github.com/lightwebinc/bcommon/walletfund"

	"github.com/lightwebinc/blogs/internal/state"
)

const withdrawHelp = `usage: blogs withdraw [-wallet URL] [-sats N] [-yes]
       blogs withdraw -redeliver TXID [-wallet URL]

Pay this home's free coin back to its BRC-100 wallet: wallet_url, -wallet
URL, or the wallet a home on one holds its key in, on this machine
(loopback only). The payment is BRC-29 to that wallet's identity key, which
the wallet is asked for: withdraw takes no address and no key, so it pays
no one else.

Only free coin is paid: mined pool coins locked to this home's fund key.
Funding trees (a stream's batch and anchor trees, and trees minted ahead),
coin a produce, anchor or sweep has taken, and payments or change not mined
yet stay. With no -sats every free coin is paid, less the fee; -sats N pays
N and keeps the change, which is spendable once it mines.

Without -yes it prints what it would pay and spends nothing. With -yes the
withdrawal is recorded in the home (withdrawals/TXID.json) before its coins
leave the pool and before it is sent; then it is handed to the wallet
(internalizeAction). A hand-over that fails loses nothing: the coin is paid
on chain, and withdraw -redeliver TXID hands it over again. A withdrawal a
stopped run recorded and did not send is sent by the next withdraw -yes or
-redeliver; one the network refuses gives its coins back to the pool.`

// withdrawal is a withdrawal's record: the payment, the coins it spends,
// and what the wallet needs to take it. It is written before the coins
// leave the pool, and before the payment is sent.
type withdrawal struct {
	Txid      string `json:"txid"`
	Wallet    string `json:"wallet"`
	Recipient string `json:"recipientIdentityKey"`
	Sender    string `json:"senderIdentityKey"`
	Prefix    string `json:"derivationPrefix"`
	Suffix    string `json:"derivationSuffix"`
	Satoshis  uint64 `json:"satoshis"`
	// BeefHex is the payment as Atomic BEEF; its output 0 pays the wallet.
	BeefHex string `json:"beef"`
	// Coins are the pool coins it spends, and Change its output back to
	// the home's fund address, if any.
	Coins  []bwallet.Output `json:"coins"`
	Change *bwallet.Output  `json:"change,omitempty"`
	// Sent is set once the settlement leg took the payment.
	Sent      bool `json:"sent,omitempty"`
	Delivered bool `json:"delivered,omitempty"`
	// Refused is why the network refused the payment: it never mines, its
	// coins are back in the pool, and it is not handed over.
	Refused string    `json:"refused,omitempty"`
	At      time.Time `json:"at"`
}

var txidPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

func withdrawalPath(home, txid string) string {
	return filepath.Join(home, "withdrawals", txid+".json")
}

func writeWithdrawal(home string, n *withdrawal) error {
	path := withdrawalPath(home, n.Txid)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(n, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(path, append(raw, '\n'))
}

func readWithdrawal(home, txid string) (*withdrawal, error) {
	raw, err := os.ReadFile(withdrawalPath(home, txid))
	if err != nil {
		return nil, err
	}
	var n withdrawal
	if err := json.Unmarshal(raw, &n); err != nil {
		return nil, fmt.Errorf("%s: %w", withdrawalPath(home, txid), err)
	}
	if n.Txid != txid {
		return nil, fmt.Errorf("%s: names withdrawal %s", withdrawalPath(home, txid), n.Txid)
	}
	return &n, nil
}

// withdrawals are the home's recorded withdrawals, oldest first.
func withdrawals(home string) ([]*withdrawal, error) {
	ents, err := os.ReadDir(filepath.Join(home, "withdrawals"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []*withdrawal
	for _, e := range ents {
		txid, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || !txidPattern.MatchString(txid) {
			continue
		}
		n, err := readWithdrawal(home, txid)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].At.Before(out[j].At) })
	return out, nil
}

// unsent reports whether a withdrawal is recorded and neither sent nor
// refused: its coins are the withdrawal's, out of the pool.
func (n *withdrawal) unsent() bool { return !n.Sent && n.Refused == "" }

// holdWithdrawn takes out of the pool every coin a recorded, unsent
// withdrawal spends, for a command that holds the home's lock. A run that
// stopped between the record and taking its coins out leaves them in the
// pool; no produce, anchor or sweep may spend one, since the next withdraw
// -yes sends the withdrawal.
func holdWithdrawn(home string, pool *bwallet.Pool) error {
	all, err := withdrawals(home)
	if err != nil {
		return err
	}
	for _, n := range all {
		if !n.unsent() {
			continue
		}
		for _, o := range n.Coins {
			if _, err := pool.Remove(o); err != nil {
				return fmt.Errorf("withdrawal %s: take its coin %s out of the pool: %w", n.Txid, o.Outpoint(), err)
			}
		}
	}
	return nil
}

// spokenFor are the outpoints of pool coins a record still names: those an
// unsent withdrawal spends, the fee coin of a funding tree signed and not
// adopted (a coin given back while its record waits one more command in
// case the tree reaches the chain), and the fee coin of a sweep in flight.
// A withdrawal pays none of them, nor counts them in its preview.
func spokenFor(home string) (map[string]bool, error) {
	out := map[string]bool{}
	all, err := withdrawals(home)
	if err != nil {
		return nil, err
	}
	for _, n := range all {
		if n.unsent() {
			for _, o := range n.Coins {
				out[o.Outpoint()] = true
			}
		}
	}
	streams, err := state.List(home)
	if err != nil {
		return nil, err
	}
	for _, name := range streams {
		st, err := state.Load(home, name)
		if err != nil {
			return nil, err
		}
		for _, p := range st.PendingTrees {
			out[p.Coin.Outpoint()] = true
		}
		for _, sw := range st.Sweeps {
			if sw.InFlight() && sw.Fee != nil {
				out[sw.Fee.Outpoint()] = true
			}
		}
	}
	return out, nil
}

// derivationToken is a BRC-29 derivation part: padded base64, as a wallet
// re-encodes it.
func derivationToken() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(b[:]), nil
}

// withdrawer is what a withdrawal runs against: the locked home's wallet,
// the chain view, the header source and the settlement leg.
type withdrawer struct {
	g       *global
	e       *homeWallet
	chain   *nodeapi.Sources
	settler publish.Settler
	arcade  *publish.Arcade
	fees    mint.Fees
}

func cmdWithdraw(ctx context.Context, g *global, args []string) error {
	fs := g.flagSet("withdraw", withdrawHelp)
	walletURL := fs.String("wallet", "", "the wallet paid (default wallet_url, or the wallet holding the home's key); loopback only")
	sats := fs.Uint64("sats", 0, "pay this many satoshis and keep the change (default every free coin, less the fee)")
	yes := fs.Bool("yes", false, "pay; without it, print what would be paid and spend nothing")
	redeliver := fs.String("redeliver", "", "hand an earlier withdrawal to the wallet again, by its txid; spends nothing new")
	fs.BoolVar(&g.walletAny, "wallet-any", false, "on a home pinned to a wallet: pay another wallet (warns)")
	if pos, err := parse(fs, args); err != nil {
		return err
	} else if len(pos) > 0 {
		return usage("withdraw takes flags only: it pays the home's own wallet, never an address or a key")
	}
	if *redeliver != "" {
		if *sats != 0 || *yes {
			return usage("-redeliver spends nothing new: it takes no -sats and no -yes")
		}
		if !txidPattern.MatchString(*redeliver) {
			return usage("-redeliver takes a txid: 64 lower-case hex digits")
		}
	}
	url, w, err := g.payWallet(*walletURL, "withdraw")
	if err != nil {
		return err
	}
	recipient, err := walletfund.Identity(ctx, w, g.cfg.Originator)
	if err != nil {
		return fmt.Errorf("the wallet at %s: %w", url, err)
	}
	if err := g.holdToPin(recipient, url, "withdraw"); err != nil {
		return err
	}
	chain, hc, err := g.chain()
	if err != nil {
		return err
	}
	if g.cfg.Settle == "" {
		return usage("settle must be configured (config key settle): arcade:URL, arc:URL, rpc:URL or tcp:host:port")
	}
	wd := &withdrawer{g: g, chain: chain}
	if wd.settler, wd.arcade, err = publish.ParseSettler(g.cfg.Settle, publish.SettleOptions{Key: g.cfg.ArcadeKey,
		RPCUser: g.cfg.RPCUser, RPCPass: g.cfg.RPCPass, RPCID: "blogs", Spends: chain}); err != nil {
		return usage("settle %s: %v", g.cfg.Settle, err)
	}
	if wd.fees, err = g.paymentFees(ctx, wd.arcade); err != nil {
		return err
	}
	unlock, err := g.lockHome()
	if err != nil {
		return err
	}
	defer unlock()
	if wd.e, err = g.openWallet(); err != nil {
		return err
	}
	if *redeliver != "" {
		return wd.redeliver(ctx, w, url, recipient, *redeliver)
	}
	// A payment held until it mines (fund -pay or fund -beef from a wallet
	// paying from coin with no block yet) becomes free coin only once its
	// proof is recorded: collected here, as produce does, so a home that
	// only funds and withdraws does not keep it for good.
	if _, _, err := g.collectHeld(ctx, wd.e.Pool, chain, hc); err != nil {
		return err
	}
	if *yes {
		// A withdrawal a stopped run recorded and did not send is sent
		// first, or its coins given back.
		if err := wd.finish(ctx); err != nil {
			return err
		}
	}
	return wd.withdraw(ctx, w, url, recipient, *sats, *yes)
}

// tip is the header source's height, for coinbase maturity.
func (wd *withdrawer) tip(ctx context.Context) (uint32, error) {
	hc, err := wd.g.headerClient()
	if err != nil {
		return 0, err
	}
	n, err := hc.CurrentHeight(ctx)
	if err != nil {
		return 0, fmt.Errorf("header source %s: %w", wd.g.cfg.HeaderURL, err)
	}
	return n, nil
}

// free are the pool's coins a withdrawal may pay: mined, mature, and
// locked to the home's fund key. Largest first.
func (wd *withdrawer) free(ctx context.Context) ([]bwallet.Output, error) {
	tip, err := wd.tip(ctx)
	if err != nil {
		return nil, err
	}
	fund, err := wd.e.Signer().FundScript()
	if err != nil {
		return nil, err
	}
	named, err := spokenFor(wd.g.cfg.Home)
	if err != nil {
		return nil, err
	}
	var out []bwallet.Output
	for _, o := range wd.e.Pool.Outputs() {
		if named[o.Outpoint()] {
			continue
		}
		if !o.Unproven && o.Derivation == nil && o.LockingScript == fund.String() && o.Spendable(tip) {
			out = append(out, o)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Satoshis > out[j].Satoshis })
	return out, nil
}

// parent is a coin's transaction with its proof: from the pool's copy, or
// the chain view.
func (wd *withdrawer) parent(ctx context.Context, o bwallet.Output) (*transaction.Transaction, error) {
	var tx *transaction.Transaction
	if o.Raw != "" {
		b, err := hex.DecodeString(o.Raw)
		if err == nil {
			tx, err = guard.ParseTransaction(b, guard.DefaultBound)
		}
		if err != nil {
			return nil, fmt.Errorf("coin %s: %w", o.Outpoint(), err)
		}
	} else {
		raw, err := wd.chain.TxRaw(ctx, o.TxID)
		if err == nil {
			tx, err = guard.ParseTransaction(raw, guard.DefaultBound)
		}
		if err != nil {
			return nil, fmt.Errorf("coin %s: its transaction: %w", o.Outpoint(), err)
		}
	}
	if tx.TxID().String() != o.TxID {
		return nil, fmt.Errorf("coin %s: the transaction read is %s", o.Outpoint(), tx.TxID())
	}
	if o.Bump != "" {
		b, err := hex.DecodeString(o.Bump)
		if err == nil {
			tx.MerklePath, err = guard.ParseBUMP(b, guard.DefaultBound)
		}
		if err != nil {
			return nil, fmt.Errorf("coin %s: its proof: %w", o.Outpoint(), err)
		}
		return tx, nil
	}
	mp, _, err := wd.chain.Proof(ctx, o.TxID)
	if err != nil {
		return nil, fmt.Errorf("coin %s: its proof: %w", o.Outpoint(), err)
	}
	tx.MerklePath = mp
	return tx, nil
}

// withdrawalSize is a signed withdrawal's size, ahead of signing: n P2PKH
// inputs and one or two P2PKH outputs, with two bytes allowed each
// signature.
func withdrawalSize(n int, change bool) int {
	outs := 1
	if change {
		outs = 2
	}
	return 10 + n*(148+2) + outs*34
}

// covers reports whether total pays sats and fee, with no sum that can
// wrap: a -sats near the top of uint64 would wrap sats+fee to a small
// number and pass a check written as total >= sats+fee.
func covers(total, sats, fee uint64) bool {
	return sats <= total && fee <= total-sats
}

// withdraw builds, records, sends and hands over one withdrawal.
func (wd *withdrawer) withdraw(ctx context.Context, w wallet.Interface, url, recipient string, sats uint64, yes bool) error {
	g, e := wd.g, wd.e
	free, err := wd.free(ctx)
	if err != nil {
		return err
	}
	policy := wd.fees
	dust := policy.Dust
	if dust == 0 {
		dust = policy.Floor
	}
	if sats != 0 && sats < dust {
		return usage("-sats %d is under the dust threshold of %d satoshis: a payment that small is not relayed", sats, dust)
	}
	var coins []bwallet.Output
	var total, fee uint64
	for _, o := range free {
		coins, total = append(coins, o), total+o.Satoshis
		if fee, err = policy.For(withdrawalSize(len(coins), sats != 0)); err != nil {
			return err
		}
		if sats != 0 && covers(total, sats, fee) {
			break
		}
	}
	switch {
	case len(coins) == 0:
		return refused("the pool holds no free coin to withdraw (funding trees, coin taken by a command, and coin waiting for a block stay); pool %d output(s), %d sat", e.Pool.Count(), e.Pool.Balance())
	case sats == 0 && total <= fee+dust:
		return refused("the free coin, %d satoshis, does not pay its own fee of %d satoshis", total, fee)
	case sats != 0 && !covers(total, sats, fee):
		return refused("the free coin, %d satoshis, cannot pay %d satoshis and the fee of %d", total, sats, fee)
	}
	pay := sats
	if pay == 0 {
		pay = total - fee
	}
	if !yes {
		fmt.Fprintf(g.stdout, "would pay %d satoshis from %d free coin(s) to the wallet at %s (identity %s) as a BRC-29 payment, fee about %d satoshis\n", pay, len(coins), url, recipient, fee)
		fmt.Fprintln(g.stdout, "nothing was spent: run again with -yes")
		if n := len(e.Pool.UnprovenTxids()); n > 0 {
			fmt.Fprintf(g.stdout, "coin from %d payment(s) not mined yet is not counted\n", n)
		}
		return nil
	}
	n := &withdrawal{Wallet: url, Recipient: recipient, Sender: e.Signer().IdentityHex(), At: time.Now().UTC()}
	if n.Prefix, err = derivationToken(); err != nil {
		return err
	}
	if n.Suffix, err = derivationToken(); err != nil {
		return err
	}
	dest, err := e.Signer().PaymentDestination(ctx, recipient, n.Prefix, n.Suffix)
	if err != nil {
		return err
	}
	change, err := e.Signer().FundScript()
	if err != nil {
		return err
	}
	// The fee is measured on the signed transaction. When it is more than
	// the estimate the coins chosen cover, one more free coin is added and
	// the payment built again, once.
	var tx *transaction.Transaction
	for try := 0; ; try++ {
		if tx, fee, err = wd.build(ctx, coins, dest, change, pay, sats != 0); err != nil {
			return err
		}
		if sats == 0 || covers(total, sats, fee) || try > 0 || len(coins) == len(free) {
			break
		}
		next := free[len(coins)]
		coins, total = append(coins, next), total+next.Satoshis
		g.say("the signed payment's fee, %d satoshis, is more than the coins chosen cover: adding coin %s and building it again", fee, next.Outpoint())
	}
	if sats == 0 {
		if total < fee+dust {
			return refused("the free coin, %d satoshis, does not pay its own fee of %d satoshis", total, fee)
		}
		tx.Outputs[0].Satoshis = total - fee
	} else {
		if !covers(total, sats, fee) {
			return refused("the free coin, %d satoshis, cannot pay %d satoshis and the fee of %d", total, sats, fee)
		}
		if rest := total - sats - fee; rest >= dust && rest > 0 {
			tx.Outputs[1].Satoshis = rest
		} else {
			tx.Outputs = tx.Outputs[:1]
		}
	}
	if err := tx.Sign(); err != nil {
		return err
	}
	beef, err := tx.AtomicBEEF(false)
	if err != nil {
		return err
	}
	n.Txid, n.Satoshis, n.BeefHex, n.Coins = tx.TxID().String(), tx.Outputs[0].Satoshis, hex.EncodeToString(beef), coins
	if len(tx.Outputs) == 2 {
		n.Change = &bwallet.Output{TxID: n.Txid, Vout: 1, Satoshis: tx.Outputs[1].Satoshis, LockingScript: change.String(),
			Raw: tx.Hex(), Unproven: true}
	}
	// Recorded before its coins leave the pool and before it is sent: a
	// run stopped after this leaves a record the next withdraw -yes sends
	// (or, if a coin went elsewhere meanwhile, gives back).
	if err := writeWithdrawal(g.cfg.Home, n); err != nil {
		return err
	}
	// Its coins leave the pool in the same step; a run stopped between the
	// two leaves them for the next locked command to take out
	// (holdWithdrawn).
	if err := holdWithdrawn(g.cfg.Home, e.Pool); err != nil {
		return err
	}
	if testKill != nil {
		testKill("withdrawal recorded")
	}
	if err := wd.send(ctx, n); err != nil {
		return err
	}
	fmt.Fprintf(g.stdout, "%s: %d satoshis paid to the wallet at %s from %d coin(s), fee %d\n  record %s\n", n.Txid, n.Satoshis, url, len(coins), total-n.Satoshis-changeOf(n), withdrawalPath(g.cfg.Home, n.Txid))
	return wd.handOver(ctx, w, n)
}

// testKill, when a test sets it, is called at the named points of a
// withdrawal, to stop the run there.
var testKill func(at string)

// build signs a withdrawal spending coins: pay to dest, and with change an
// output back to the fund script, both amounts to be set by the caller. It
// answers the fee the signed transaction's size needs.
func (wd *withdrawer) build(ctx context.Context, coins []bwallet.Output, dest, change *script.Script, pay uint64, withChange bool) (*transaction.Transaction, uint64, error) {
	e := wd.e
	tx := transaction.NewTransaction()
	for _, o := range coins {
		p, err := wd.parent(ctx, o)
		if err != nil {
			return nil, 0, err
		}
		tx.AddInput(&transaction.TransactionInput{SourceTXID: p.TxID(), SourceTxOutIndex: o.Vout, SourceTransaction: p,
			SequenceNumber: transaction.MaxTxInSequenceNum, UnlockingScriptTemplate: e.Signer().FundUnlocker()})
	}
	tx.AddOutput(&transaction.TransactionOutput{Satoshis: pay, LockingScript: dest})
	if withChange {
		tx.AddOutput(&transaction.TransactionOutput{LockingScript: change})
	}
	if err := tx.Sign(); err != nil {
		return nil, 0, err
	}
	fee, err := wd.fees.For(tx.Size() + 2*len(coins))
	if err != nil {
		return nil, 0, err
	}
	return tx, fee, nil
}

// changeOf is what a withdrawal pays back to the home.
func changeOf(n *withdrawal) uint64 {
	if n.Change == nil {
		return 0
	}
	return n.Change.Satoshis
}

// send takes a recorded withdrawal's coins out of the pool and sends it.
// The network refusing it for good (the chain view names another spender
// of one of its coins) marks it refused and gives back every coin the
// chain view shows unspent. Any other failure leaves it recorded and
// unsent, its coins out of the pool, for the next withdraw -yes.
func (wd *withdrawer) send(ctx context.Context, n *withdrawal) error {
	g, pool := wd.g, wd.e.Pool
	for _, o := range n.Coins {
		if _, err := pool.Remove(o); err != nil {
			return fmt.Errorf("withdrawal %s: take its coin %s out of the pool: %w", n.Txid, o.Outpoint(), err)
		}
	}
	tx, err := withdrawalTx(n)
	if err != nil {
		return err
	}
	serr := wd.settler.Submit(ctx, tx)
	if why := wd.refusal(ctx, tx, serr); why != "" {
		return wd.refuse(ctx, n, why)
	}
	if serr != nil {
		return fmt.Errorf("withdrawal %s is recorded and was not sent (%w): the next blogs withdraw -yes, or withdraw -redeliver %s, sends it", n.Txid, serr, n.Txid)
	}
	// The change is the pool's from here, spendable once it mines; it is
	// added before the record says sent, and adding it twice adds it once.
	if n.Change != nil {
		if _, err := pool.Add(*n.Change); err != nil {
			return fmt.Errorf("withdrawal %s is sent and its change was not added to the pool: %w", n.Txid, err)
		}
	}
	n.Sent = true
	if err := writeWithdrawal(g.cfg.Home, n); err != nil {
		return fmt.Errorf("withdrawal %s is sent and its record could not say so (the next withdraw -yes sends it again, which is harmless): %w", n.Txid, err)
	}
	return nil
}

// withdrawalTx is a recorded withdrawal's transaction.
func withdrawalTx(n *withdrawal) (*transaction.Transaction, error) {
	b, err := hex.DecodeString(n.BeefHex)
	if err != nil {
		return nil, fmt.Errorf("withdrawal %s: its record: %w", n.Txid, err)
	}
	_, tx, _, err := guard.ParseBEEF(b, guard.DefaultBound)
	if err != nil || tx == nil {
		return nil, fmt.Errorf("withdrawal %s: its record does not hold the payment: %v", n.Txid, err)
	}
	if tx.TxID().String() != n.Txid {
		return nil, fmt.Errorf("withdrawal %s: its record holds transaction %s", n.Txid, tx.TxID())
	}
	return tx, nil
}

// refusal is why the network will never mine tx, or "" while it still
// might: only the chain view naming another transaction as the spender of
// one of its inputs, as for a sweep. A leg's refusal alone is also what a
// second submission of a transaction already taken is answered with.
func (wd *withdrawer) refusal(ctx context.Context, tx *transaction.Transaction, err error) string {
	if _, _, perr := wd.chain.Proof(ctx, tx.TxID().String()); perr == nil {
		return ""
	}
	spent := chainview.SpentElsewhereIn(ctx, wd.chain, tx)
	if spent == "" {
		return ""
	}
	if why, ok := chainview.RefusedAnswer(err); ok {
		return spent + " (" + why + ")"
	}
	return spent
}

// refuse marks a withdrawal refused, gives back to the pool each of its
// coins the chain view shows unspent, and takes its change out.
func (wd *withdrawer) refuse(ctx context.Context, n *withdrawal, why string) error {
	pool := wd.e.Pool
	var back []string
	for _, o := range n.Coins {
		by, err := wd.chain.Spender(ctx, o.TxID, o.Vout)
		switch {
		case err != nil:
			back = append(back, fmt.Sprintf("%s kept out: the chain view could not say whether it is spent (%v)", o.Outpoint(), err))
		case by != "":
			back = append(back, fmt.Sprintf("%s is spent by %s", o.Outpoint(), by))
		default:
			if err := pool.Return(o); err != nil {
				back = append(back, fmt.Sprintf("%s could not be given back: %v", o.Outpoint(), err))
			} else {
				back = append(back, fmt.Sprintf("%s (%d sat) is back in the pool", o.Outpoint(), o.Satoshis))
			}
		}
	}
	if n.Change != nil {
		if _, err := pool.Remove(*n.Change); err != nil {
			return err
		}
	}
	n.Refused = why
	if err := writeWithdrawal(wd.g.cfg.Home, n); err != nil {
		return err
	}
	return refused("withdrawal %s was refused by the network: %s; nothing was paid; %s", n.Txid, why, strings.Join(back, "; "))
}

// finish sends every withdrawal a stopped run recorded and did not send.
func (wd *withdrawer) finish(ctx context.Context) error {
	all, err := withdrawals(wd.g.cfg.Home)
	if err != nil {
		return err
	}
	for _, n := range all {
		if n.Sent || n.Refused != "" {
			continue
		}
		wd.g.say("withdrawal %s was recorded and not sent: sending it", n.Txid)
		if err := wd.send(ctx, n); err != nil {
			return err
		}
		wd.g.say("withdrawal %s sent; hand it to the wallet with blogs withdraw -redeliver %s", n.Txid, n.Txid)
	}
	return nil
}

// handOver gives the wallet the payment (internalizeAction) and records
// that it took it.
func (wd *withdrawer) handOver(ctx context.Context, w wallet.Interface, n *withdrawal) error {
	beef, err := hex.DecodeString(n.BeefHex)
	if err != nil {
		return fmt.Errorf("withdrawal %s: its record: %w", n.Txid, err)
	}
	if err := walletfund.Remit(ctx, w, wd.g.cfg.Originator, beef, 0, n.Prefix, n.Suffix, n.Sender, "Withdrawal from a blogs producer"); err != nil {
		return incomplete("withdrawal %s is paid on chain and the wallet did not take it (%v): nothing is lost; hand it over again with blogs withdraw -redeliver %s", n.Txid, err, n.Txid)
	}
	n.Delivered = true
	if err := writeWithdrawal(wd.g.cfg.Home, n); err != nil {
		wd.g.say("withdrawal %s: the wallet took it, and its record could not say so: %v", n.Txid, err)
	}
	fmt.Fprintf(wd.g.stdout, "the wallet took withdrawal %s\n", n.Txid)
	return nil
}

// redeliver hands a recorded withdrawal to the wallet again: the wallet
// it pays, and never one the network refused. One recorded and not sent
// is sent first.
func (wd *withdrawer) redeliver(ctx context.Context, w wallet.Interface, url, recipient, txid string) error {
	n, err := readWithdrawal(wd.g.cfg.Home, txid)
	if errors.Is(err, os.ErrNotExist) {
		return usage("this home recorded no withdrawal %s", txid)
	}
	if err != nil {
		return err
	}
	if n.Refused != "" {
		return refused("withdrawal %s was refused by the network (%s): it never mines, and it is not handed over", txid, n.Refused)
	}
	if n.Recipient != recipient {
		return usage("withdrawal %s pays the wallet whose identity key is %s, and the wallet at %s answers %s: hand it to that wallet", txid, n.Recipient, url, recipient)
	}
	if !n.Sent {
		if err := wd.send(ctx, n); err != nil {
			return err
		}
	}
	if n.Delivered {
		wd.g.say("withdrawal %s was taken by the wallet before: handing it over again", txid)
	}
	return wd.handOver(ctx, w, n)
}
