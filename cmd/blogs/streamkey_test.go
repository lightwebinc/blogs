package main

import (
	"bufio"
	"context"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lightwebinc/bcommon/bwallet"

	"github.com/lightwebinc/blogs/internal/produce"
	"github.com/lightwebinc/blogs/internal/state"
)

// Each stream is under a key of its own, made from the home's wallet: one
// key per stream id, the same key again from the same wallet, none of them
// the home's identity key. Each is queued for the principal's index.
func TestAStreamHasAKeyOfItsOwn(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	a, ka := h.producer()
	b, kb := h.streamNew("other")
	if ka == kb || ka == h.identity || kb == h.identity {
		t.Fatalf("keys: %s %s, home %s", ka, kb, h.identity)
	}
	for s, k := range map[string]string{a: ka, b: kb} {
		st, err := state.Load(h.home, s)
		if err != nil {
			t.Fatal(err)
		}
		if st.Identity != k || st.Label != "blogs/stream/"+s {
			t.Fatalf("state of %s: identity %s label %q", s, st.Identity, st.Label)
		}
	}

	e, err := bwallet.Open(h.home, produce.Profile)
	if err != nil {
		t.Fatal(err)
	}
	w := &homeWallet{signer: e.Signer(), Pool: e.Pool}
	ctx := context.Background()
	k, label, err := newStreamKey(ctx, w, a)
	if err != nil || k.Hex() != ka || label != "blogs/stream/"+a {
		t.Fatalf("the key again: %v %q %v", k, label, err)
	}
	st, _ := state.Load(h.home, a)
	if s, err := streamSigner(ctx, w, st); err != nil || s.IdentityHex() != ka {
		t.Fatalf("signer: %v", err)
	}
	// A state naming a key this wallet does not make for the stream is
	// refused, not signed for under another key.
	st.Identity = kb
	if _, err := streamSigner(ctx, w, st); err == nil {
		t.Fatal("a stream recording another key was signed for")
	}
	st.Identity, st.Label = ka, "blogs/stream/"+b
	if _, err := streamSigner(ctx, w, st); err == nil {
		t.Fatal("a stream recording another stream's label was signed for")
	}

	// Both streams are queued for the principal's sealed index.
	f, err := os.Open(filepath.Join(h.home, "borg-queue-default.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	got := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var q struct {
			Entry struct {
				App, Unit, Label string
				Key              []byte
			} `json:"entry"`
		}
		if err := json.Unmarshal(sc.Bytes(), &q); err != nil {
			t.Fatal(err)
		}
		if q.Entry.App != "blogs" || q.Entry.Label != "blogs/stream/"+q.Entry.Unit {
			t.Fatalf("entry %+v", q.Entry)
		}
		got[q.Entry.Unit] = hex.EncodeToString(q.Entry.Key)
	}
	if got[a] != ka || got[b] != kb {
		t.Fatalf("index queue %v", got)
	}
}

// A stream made before streams had keys of their own stays under the
// home's identity key: produced, read and verified as before.
func TestAnOlderStreamKeepsTheHomeIdentity(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.producer()
	const old = "old_abcdefghij"
	if _, err := state.Create(h.home, old, h.identity); err != nil {
		t.Fatal(err)
	}
	r := h.produce("one\ntwo\n", old, "-max-lines", "1")
	if r.code != 0 {
		t.Fatalf("produce: %s", r.stderr)
	}
	r = h.must("", "read", old, h.identity)
	if r.stdout != "one\ntwo\n" {
		t.Fatalf("read printed %q\n%s", r.stdout, r.stderr)
	}
	if d := h.must("", "doctor").stdout; !strings.Contains(d, "producer "+h.identity+" (the home's identity key)") {
		t.Fatalf("doctor:\n%s", d)
	}
}
