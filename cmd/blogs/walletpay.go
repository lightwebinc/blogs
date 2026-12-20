package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/bsv-blockchain/go-sdk/wallet"

	"github.com/lightwebinc/bcommon/bwallet"
	"github.com/lightwebinc/bcommon/guard"
	"github.com/lightwebinc/bcommon/jsonwallet"
	"github.com/lightwebinc/bcommon/walletfund"
	"github.com/lightwebinc/bcommon/wirewallet"
)

// payTimeout bounds a paying wallet's calls: a spend waits on its user's
// approval, so it is long.
const payTimeout = 5 * time.Minute

// lockWait is how long a command waits for a home another command holds.
var lockWait = 30 * time.Second

// openPayer is the BRC-100 wallet at url, loopback only. Tests replace it.
var openPayer = func(originator, url string) (wallet.Interface, error) {
	return jsonwallet.Open(originator, url, payTimeout)
}

// payWallet is the BRC-100 wallet a payment to or from this home goes
// through: flag, else wallet_url, else the wallet that holds the home's
// key; loopback only.
func (g *global) payWallet(flag, use string) (string, wallet.Interface, error) {
	url := flag
	if url == "" {
		url = g.cfg.PayURL()
	}
	if url == "" {
		return "", nil, usage("%s needs a wallet: -wallet URL, config key wallet_url, or a home on a wallet of its own (wallet = wire:<URL>)", use)
	}
	if err := wirewallet.CheckURL(strings.TrimPrefix(url, jsonwallet.Scheme)); err != nil {
		return "", nil, usage("-wallet: %v", err)
	}
	w, err := openPayer(g.cfg.Originator, url)
	if err != nil {
		return "", nil, fmt.Errorf("the wallet at %s: %w", url, err)
	}
	return url, w, nil
}

// pinned is the identity key keyholder.json pins, or "" for a home with
// no pin (an embedded home).
func (g *global) pinned() string {
	b, err := os.ReadFile(filepath.Join(g.cfg.Home, keyholderFile))
	if err != nil {
		return ""
	}
	var p walletPin
	if json.Unmarshal(b, &p) != nil {
		return ""
	}
	return p.Identity
}

// holdToPin holds the wallet a payment goes to or from, whose identity key
// is id, to the home's pin: on a home on a wallet of its own, the wallet
// must be that one, unless -wallet-any, which warns. A home with no pin
// says which identity the payment goes through.
func (g *global) holdToPin(id, url, use string) error {
	pin := g.pinned()
	switch {
	case pin == "":
		g.say("%s goes through the wallet at %s, identity key %s", use, url, id)
	case id == pin:
	case !g.walletAny:
		return refused("%s: the wallet at %s answers identity key %s, and this home is pinned to %s (%s): pass -wallet-any to use another wallet", use, url, id, pin, keyholderFile)
	default:
		g.say("WARNING: -wallet-any: %s goes through the wallet at %s, identity key %s, not this home's pinned %s", use, url, id, pin)
	}
	return nil
}

// fundFromWallet has a BRC-100 wallet pay sats to the home's fund address
// and takes the payment, as fund -beef takes the BEEF a wallet hands over.
//
// Why: a home funded by "pay the address, then fund -txid" needs a person
// to copy an address into a wallet and a txid back. The wallet can make
// the payment itself, choose its coins and keep its change; blogs takes
// what it answers. A payment not mined yet is held in the pool until its
// proof arrives, which the next produce, anchor, sweep or withdraw collects.
//
// The wallet pays before the home is locked: the lock is taken only to
// import the payment and add it to the pool, so a producer never waits on
// a wallet's prompt. A run that stops between the two loses nothing: the
// coin is at the fund address, and fund -txid takes it.
func (g *global) fundFromWallet(ctx context.Context, flag string, sats uint64, minedOnly bool) error {
	url, w, err := g.payWallet(flag, "fund -pay")
	if err != nil {
		return err
	}
	id, err := walletfund.Identity(ctx, w, g.cfg.Originator)
	if err != nil {
		return fmt.Errorf("the wallet at %s: %w", url, err)
	}
	if err := g.holdToPin(id, url, "fund -pay"); err != nil {
		return err
	}
	hc, err := g.headerClient()
	if err != nil {
		return err
	}
	// The fund script only: the pool is not spent or written until the
	// lock is held.
	opened, err := g.openWallet()
	if err != nil {
		return err
	}
	fund, err := opened.Signer().FundScript()
	if err != nil {
		return err
	}
	// A produce or ingest holds the home for as long as it runs: one found
	// running now is said before anything is paid, not after.
	probe, err := g.lockHome()
	if err != nil {
		return err
	}
	probe()
	g.say("asking the wallet at %s to pay %d satoshis to the fund address", url, sats)
	g.say("waiting for the wallet to approve (up to %s); the home is not locked meanwhile. If this stops after the wallet paid, blogs fund -txid TXID takes the payment", payTimeout)
	p, err := walletfund.Pay(ctx, w, g.cfg.Originator, fund, sats, "Fund a blogs producer")
	var pending *walletfund.PendingError
	if errors.As(err, &pending) {
		return incomplete("the wallet paid in %s and did not hand the payment over: take it once it has a block with blogs fund -txid %s", pending.Txid, pending.Txid)
	}
	if err != nil {
		return err
	}
	// A wallet may answer the transaction without its txid.
	if (p.Txid == "" || strings.Trim(p.Txid, "0") == "") && len(p.BEEF) > 0 {
		if _, _, id, perr := guard.ParseBEEF(p.BEEF, guard.DefaultBound); perr == nil && id != nil {
			p.Txid = id.String()
		}
	}
	if len(p.BEEF) == 0 {
		return incomplete("the wallet paid in %s and handed over no transaction: take it once it has a block with blogs fund -txid %s", p.Txid, p.Txid)
	}
	unlock, err := g.lockHome()
	if err != nil {
		return fmt.Errorf("the wallet paid in %s, and the home could not be locked to take it (%w): take it with blogs fund -txid %s", p.Txid, err, p.Txid)
	}
	defer unlock()
	e, err := g.openWallet()
	if err != nil {
		return fmt.Errorf("the wallet paid in %s, and the home could not be opened to take it (%w): take it with blogs fund -txid %s", p.Txid, err, p.Txid)
	}
	im, err := bwallet.ImportBEEF(ctx, p.BEEF, fund, hc, bwallet.ImportOptions{RefuseUnmined: minedOnly})
	if err != nil {
		// The wallet paid: the coin is at the fund address whatever the
		// import says. The usual reason is a payment from the wallet's own
		// change that has not mined, two unmined hops from a proof.
		switch {
		case errors.Is(err, bwallet.ErrUnprovenParent), errors.Is(err, bwallet.ErrUnmined):
			return incomplete("the wallet paid in %s, which cannot be taken before it mines (%v): take it once it has a block with blogs fund -txid %s", p.Txid, err, p.Txid)
		case errors.Is(err, bwallet.ErrPaysNothing):
			return refused("the wallet answered transaction %s, which pays nothing to the fund address: %v", p.Txid, err)
		}
		return fmt.Errorf("the wallet paid in %s, and it was not taken (%w): take it with blogs fund -txid %s once it has a block", p.Txid, err, p.Txid)
	}
	g.say("paid by the wallet at %s in %s", url, p.Txid)
	if err := g.addImport(e, im); err != nil {
		return err
	}
	// A wallet that paid another amount is taken as it paid: the coin is
	// the home's either way, and the run says so and fails.
	if im.Sats != sats {
		g.say("WARNING: the wallet was asked for %d satoshis and payment %s pays the fund address %d: it is taken as it is", sats, p.Txid, im.Sats)
		return refused("payment %s pays %d satoshis, not the %d asked for (taken into the pool as it is)", p.Txid, im.Sats, sats)
	}
	return nil
}
