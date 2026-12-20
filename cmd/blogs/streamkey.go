package main

import (
	"context"
	"fmt"

	"github.com/lightwebinc/bcommon/bwallet"
	"github.com/lightwebinc/bcommon/contextkey"
	"github.com/lightwebinc/bcommon/principal"

	"github.com/lightwebinc/blogs/internal/produce"
	"github.com/lightwebinc/blogs/internal/state"
)

// indexApp is the application name blogs queues its streams under in the
// principal's sealed index.
const indexApp = "blogs"

// streamLabel is the context label of a stream's producer key,
// "blogs/stream/<stream>" (docs/spec.md section 6.1). Frozen: another label
// makes another key, and the stream's records name the old one.
func streamLabel(stream string) (string, error) {
	return contextkey.Label("blogs", "stream", stream)
}

// contextSigner views a context key as a Signer: it signs the stream's
// records, trees and anchors, and holds no coin (the home's pool pays,
// through the home's own Signer).
func contextSigner(k *contextkey.Key, w *homeWallet) *bwallet.Signer {
	return &bwallet.Signer{Interface: k.Wallet, Identity: k.Public, Originator: w.Originator(), Mainnet: w.Mainnet(), Profile: produce.Profile}
}

// newStreamKey makes the producer key of a new stream from the home's
// wallet.
func newStreamKey(ctx context.Context, w *homeWallet, stream string) (*contextkey.Key, string, error) {
	label, err := streamLabel(stream)
	if err != nil {
		return nil, "", fmt.Errorf("stream %s: %w", stream, err)
	}
	k, err := contextkey.Derive(ctx, w.Wallet(), w.Originator(), label)
	if err != nil {
		return nil, "", fmt.Errorf("stream %s: producer key: %w", stream, err)
	}
	return k, label, nil
}

// streamSigner is the Signer of a stream: the home's for a stream made
// under the home's identity key, else the context key its label makes,
// which must be the key the stream recorded.
func streamSigner(ctx context.Context, w *homeWallet, st *state.Stream) (*bwallet.Signer, error) {
	if st.Label == "" {
		return w.Signer(), nil
	}
	if want, err := streamLabel(st.Stream); err != nil || want != st.Label {
		return nil, fmt.Errorf("stream %s: state names label %q, not this stream's", st.Stream, st.Label)
	}
	k, err := contextkey.Derive(ctx, w.Wallet(), w.Originator(), st.Label)
	if err != nil {
		return nil, fmt.Errorf("stream %s: producer key: %w", st.Stream, err)
	}
	if k.Hex() != st.Identity {
		return nil, fmt.Errorf("stream %s belongs to producer key %s; this home's wallet makes %s for it (another wallet?)", st.Stream, st.Identity, k.Hex())
	}
	return contextSigner(k, w), nil
}

// indexStream queues a new stream's key for the principal's sealed index
// (bcommon principal, the wallet's organization of one in borg). Nothing
// reaches a chain here: borg's index verbs, run with -app-home on this
// home, commit the queue. It is best effort: the stream exists either way.
func indexStream(ctx context.Context, w *homeWallet, home, stream string, k *contextkey.Key) error {
	p, err := principal.Ensure(ctx, principal.Options{Wallet: w.Wallet(), Originator: w.Originator(), Home: home})
	if err != nil {
		return err
	}
	return p.Record(principal.Entry{App: indexApp, Unit: stream, Key: k.Public.Compressed(), Label: k.Label})
}
