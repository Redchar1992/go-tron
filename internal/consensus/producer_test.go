package consensus

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/block"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

type fakeChain struct {
	head *core.Block
	push int
}

func (c *fakeChain) HeadBlock() *core.Block { return c.head }

func (c *fakeChain) PushBlock(b *core.Block) error {
	c.head = b
	c.push++
	return nil
}

func emptyParent(t *testing.T) *core.Block {
	t.Helper()
	root, err := block.CalcTxTrieRoot(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &core.Block{BlockHeader: &core.BlockHeader{RawData: &core.BlockHeaderRaw{
		Number: 0, Timestamp: 1000, TxTrieRoot: root,
	}}}
}

func TestProducerRejectsUnsignedPublicProduction(t *testing.T) {
	p := NewProducer(&fakeChain{head: emptyParent(t)}, ProducerConfig{Address: []byte{0x41, 1}})
	if _, err := p.ProduceOnce(time.UnixMilli(2000)); !errors.Is(err, ErrUnsignedProduction) {
		t.Fatalf("ProduceOnce error = %v, want ErrUnsignedProduction", err)
	}
	if err := p.Start(context.Background()); !errors.Is(err, ErrUnsignedProduction) {
		t.Fatalf("Start error = %v, want ErrUnsignedProduction", err)
	}
}

func TestProducerBuildsAndSignsPrivateBringupBlock(t *testing.T) {
	chain := &fakeChain{head: emptyParent(t)}
	var signed []byte
	p := NewProducer(chain, ProducerConfig{
		Address:       []byte{0x41, 2},
		AllowUnsigned: false,
		Rules:         Rules{RequireWitness: true, RequireSignature: true},
		Signer: func(digest []byte) ([]byte, error) {
			signed = append([]byte(nil), digest...)
			return []byte("signature"), nil
		},
	})
	p.cfg.Rules.VerifySignature = func(_ []byte, signature, _ []byte) bool {
		return bytes.Equal(signature, []byte("signature"))
	}
	b, err := p.ProduceOnce(time.UnixMilli(2000))
	if err != nil {
		t.Fatalf("ProduceOnce: %v", err)
	}
	if chain.push != 1 || b.GetBlockHeader().GetRawData().GetNumber() != 1 {
		t.Fatalf("push=%d block=%d, want one block 1", chain.push, b.GetBlockHeader().GetRawData().GetNumber())
	}
	digest, err := block.HeaderRawHash(b.BlockHeader.RawData)
	if err != nil {
		t.Fatal(err)
	}
	id, err := block.ID(b)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(signed, digest) || bytes.Equal(signed, id) || len(b.GetBlockHeader().GetWitnessSignature()) == 0 {
		t.Fatalf("signer did not receive original raw digest or signature missing: digest=%x sig=%x", signed, b.GetBlockHeader().GetWitnessSignature())
	}
	if err := (Rules{RequireWitness: true, RequireSignature: true, VerifySignature: func(_ []byte, signature, _ []byte) bool {
		return bytes.Equal(signature, []byte("signature"))
	}}).ValidateChild(emptyParent(t), b, time.UnixMilli(2000)); err != nil {
		t.Fatalf("ValidateChild: %v", err)
	}
}

func TestProducerStartStopsWithContext(t *testing.T) {
	chain := &fakeChain{head: emptyParent(t)}
	ctx, cancel := context.WithCancel(context.Background())
	p := NewProducer(chain, ProducerConfig{Address: []byte{0x41, 3}, AllowUnsigned: true, Interval: time.Hour})
	if err := p.Start(ctx); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for chain.push == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if !p.Running() || chain.push != 1 {
		t.Fatalf("running=%v pushes=%d, want running and immediate block", p.Running(), chain.push)
	}
	cancel()
	// Context cancellation is observed by the scheduler; Stop is idempotent and joins it.
	if err := p.Stop(); err != nil {
		t.Fatal(err)
	}
	if p.Running() {
		t.Fatal("producer still running after Stop")
	}
	if err := p.Stop(); err != nil {
		t.Fatal(err)
	}
}

func TestProducerSkipsSlotsAssignedToAnotherWitness(t *testing.T) {
	chain := &fakeChain{head: emptyParent(t)}
	p := NewProducer(chain, ProducerConfig{
		Address:       []byte{0x41, 1},
		AllowUnsigned: true,
		Rules: Rules{Witnesses: [][]byte{
			{0x41, 1}, {0x41, 2},
		}},
	})
	if _, err := p.ProduceOnce(time.UnixMilli(2000)); !errors.Is(err, ErrNotScheduled) {
		t.Fatalf("ProduceOnce error = %v, want ErrNotScheduled", err)
	}
	if chain.push != 0 {
		t.Fatal("unscheduled producer pushed a block")
	}
}

func TestRulesResolveRotatingScheduleAtValidationTime(t *testing.T) {
	active := [][]byte{{0x41, 1}, {0x41, 2}}
	rules := Rules{
		RequireWitness:  true,
		RequireSchedule: true,
		Schedule: func(number int64) []byte {
			return ScheduledWitness(active, number-1)
		},
	}
	parent := emptyParent(t)
	child, err := BuildEmptyBlock(parent, active[0], time.UnixMilli(2000), 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := rules.ValidateChild(parent, child, time.UnixMilli(2000)); err != nil {
		t.Fatalf("initial rotating schedule rejected child: %v", err)
	}
	active = [][]byte{{0x41, 9}, {0x41, 8}}
	if err := rules.ValidateChild(parent, child, time.UnixMilli(2000)); !errors.Is(err, ErrWitnessInvalid) {
		t.Fatalf("rotated schedule error = %v, want ErrWitnessInvalid", err)
	}
}

func TestShadowRetainsBoundedReportsAndCountsMismatches(t *testing.T) {
	shadow := NewShadow(1)
	block1 := emptyParent(t)
	if got := shadow.Observe(block1, block1); !got.BlockIDMatch || !got.NumberMatch || !got.ParentMatch || !got.TxRootMatch {
		t.Fatalf("equal shadow report = %+v, want all matches", got)
	}
	block2 := emptyParent(t)
	block2.GetBlockHeader().GetRawData().Number = 2
	if got := shadow.Observe(block1, block2); got.BlockIDMatch {
		t.Fatal("different headers unexpectedly matched")
	}
	reports, mismatches := shadow.Reports()
	if len(reports) != 1 || mismatches != 1 {
		t.Fatalf("reports=%d mismatches=%d, want bounded 1/1", len(reports), mismatches)
	}
}
