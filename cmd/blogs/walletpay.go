package main

import (
	"context"
	"errors"
	"fmt"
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

// lockWait is how long a command waits for a home another command holds:
// longer than a fund -pay can wait for its wallet.
var lockWait = payTimeout + 30*time.Second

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

// fundFromWallet has a BRC-100 wallet pay sats to the home's fund address
// and takes the payment, as fund -beef takes the BEEF a wallet hands over.
//
// Why: a home funded by "pay the address, then fund -txid" needs a person
// to copy an address into a wallet and a txid back. The wallet can make
// the payment itself, choose its coins and keep its change; blogs takes
// what it answers. A payment not mined yet is held in the pool until its
// proof arrives, which the next produce, anchor or sweep collects.
func (g *global) fundFromWallet(ctx context.Context, flag string, sats uint64, minedOnly bool) error {
	url, w, err := g.payWallet(flag, "fund -pay")
	if err != nil {
		return err
	}
	hc, err := g.headerClient()
	if err != nil {
		return err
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
	g.say("asking the wallet at %s to pay %d satoshis to the fund address", url, sats)
	g.say("waiting for the wallet to approve (up to %s; the home stays locked meanwhile, and other blogs commands wait)", payTimeout)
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
	g.say("paid by the wallet at %s", url)
	return g.addImport(e, im)
}
