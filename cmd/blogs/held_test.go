package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bsv-blockchain/go-sdk/chainhash"
	ec "github.com/bsv-blockchain/go-sdk/primitives/ec"
	"github.com/bsv-blockchain/go-sdk/script"
	"github.com/bsv-blockchain/go-sdk/transaction"
	"github.com/lightwebinc/bcommon/bwallet"
	"github.com/lightwebinc/blogs/internal/testchain"
)

// fixedProofs is a chain view that checks nothing it serves: collectHeld
// must check each proof against the header source itself.
type fixedProofs map[string]*transaction.MerklePath

func (f fixedProofs) Proof(_ context.Context, txid string) (*transaction.MerklePath, uint32, error) {
	mp := f[txid]
	if mp == nil {
		return nil, 0, nil
	}
	return mp, mp.BlockHeight, nil
}

// collectHeld records a proof only once the header source confirms it,
// even from a chain view that checks nothing, and a proof that cannot be
// recorded stops the run.
func TestCollectHeldChecksTheProof(t *testing.T) {
	ctx := context.Background()
	c := testchain.New(700)
	k, err := ec.NewPrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	a, err := script.NewAddressFromPublicKey(k.PubKey(), false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Generate(1, a.AddressString); err != nil {
		t.Fatal(err)
	}
	ids := c.Txids()
	if len(ids) == 0 {
		t.Fatal("no mined transaction")
	}
	txid := ids[len(ids)-1]
	good, height, ok := c.Proof(txid)
	if !ok {
		t.Fatalf("%s is not mined", txid)
	}
	id, _ := chainhash.NewHashFromHex(txid)
	other := chainhash.DoubleHashH([]byte("not the sibling"))
	yes := true
	bad := &transaction.MerklePath{BlockHeight: height, Path: [][]*transaction.PathElement{{
		{Offset: 0, Hash: id, Txid: &yes}, {Offset: 1, Hash: &other},
	}}}

	dir := t.TempDir()
	pool, err := bwallet.LoadPool(filepath.Join(dir, "wallet.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Add(bwallet.Output{TxID: txid, Vout: 0, Satoshis: 1000, LockingScript: "76a914" + strings.Repeat("00", 20) + "88ac", Unproven: true}); err != nil {
		t.Fatal(err)
	}
	var errb bytes.Buffer
	g := &global{stderr: &errb}

	n, unchecked, err := g.collectHeld(ctx, pool, fixedProofs{txid: bad}, c)
	if err != nil || n != 0 || len(unchecked) != 1 || len(pool.UnprovenTxids()) != 1 {
		t.Fatalf("a bad proof: n %d unchecked %v err %v, unproven %v", n, unchecked, err, pool.UnprovenTxids())
	}
	if !strings.Contains(errb.String(), "does not check against the header source") {
		t.Fatalf("said: %s", errb.String())
	}

	// A good proof that cannot be saved stops the run.
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if _, _, err := g.collectHeld(ctx, pool, fixedProofs{txid: good}, c); err == nil {
		t.Fatal("a proof that could not be saved went on")
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	reloaded, err := bwallet.LoadPool(filepath.Join(dir, "wallet.json"))
	if err != nil {
		t.Fatal(err)
	}
	n, unchecked, err = g.collectHeld(ctx, reloaded, fixedProofs{txid: good}, c)
	if err != nil || n != 1 || len(unchecked) != 0 || len(reloaded.UnprovenTxids()) != 0 {
		t.Fatalf("a good proof: n %d unchecked %v err %v", n, unchecked, err)
	}
}
