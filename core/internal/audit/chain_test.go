package audit

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

func chain(n int) []Entry {
	var out []Entry
	prev, seq := GenesisHash, int64(0)
	for i := 0; i < n; i++ {
		e := Build(seq, prev, EventAuthorizationDecided, uuid.New(), "c", []byte(`{"i":`+i64s(int64(i))+`}`), time.Unix(1700000000, int64(i)*1000))
		out = append(out, e)
		prev, seq = e.EntryHash, e.Seq
	}
	return out
}

func verify(es []Entry) *Verifier {
	v := NewVerifier(1, GenesisHash)
	for _, e := range es {
		if !v.Check(e) {
			break
		}
	}
	return v
}

func TestValidChain(t *testing.T) {
	v := verify(chain(10))
	if v.Broken != nil || v.Checked != 10 || len(v.LastHash()) != 32 {
		t.Fatalf("%+v", v.Broken)
	}
}

func TestTamperDetection(t *testing.T) {
	cases := map[string]struct {
		mut  func(es []Entry)
		kind string
	}{
		"payload edited":         {func(es []Entry) { es[4].PayloadCanonical = []byte(`{"i":999}`) }, FailPayloadHash},
		"payload+hash rewritten": {func(es []Entry) { es[4].PayloadCanonical = []byte(`x`); es[4].PayloadHash = PayloadHash([]byte(`x`)) }, FailEntryHash},
		"timestamp back-dated":   {func(es []Entry) { es[4].CreatedAt = es[4].CreatedAt.Add(-time.Hour) }, FailEntryHash},
		"prev hash edited":       {func(es []Entry) { es[4].PrevHash = make([]byte, 32) }, FailPrevHash},
	}
	for name, c := range cases {
		es := chain(10)
		c.mut(es)
		v := verify(es)
		if v.Broken == nil || v.Broken.Seq != 5 || v.Broken.Failure != c.kind {
			t.Errorf("%s: got %+v", name, v.Broken)
		}
		if v.Check(es[9]) {
			t.Error("Check must keep failing after a break")
		}
	}
	es := chain(10)
	es = append(es[:4], es[5:]...) // delete seq 5
	if v := verify(es); v.Broken == nil || v.Broken.Failure != FailSeqGap || v.Broken.Seq != 5 {
		t.Errorf("deletion: %+v", v.Broken)
	}
}
