package node

import (
	"bytes"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/khaos"
)

func TestManagerLocalTxIDFailedFork(t *testing.T) {
	m, root, r := indexManager(t)
	x, y := indexTransfer(t, 1), indexTransfer(t, 2)
	main := mkBlock(t, 1, root, 1000, x)
	side := mkBlock(t, 1, root, 1100, y)
	if err := m.PushBlock(main); err != nil {
		t.Fatal(err)
	}
	before, events := trcState(t, m), indexTrace(t, m, r, x, y)
	if err := m.PushBlock(side); err != nil {
		t.Fatal(err)
	}
	if events != indexTrace(t, m, r, x, y) || !reflect.DeepEqual(before, trcState(t, m)) {
		t.Fatal("unelected side affected state")
	}
	sid, err := block.ID(side)
	if err != nil {
		t.Fatal(err)
	}
	bad := mkBlock(t, 2, sid, 2100, timedTransfer(t, addrA, addrC, 4_000_000))
	bid, err := block.ID(bad)
	if err != nil {
		t.Fatal(err)
	}
	push := m.PushBlock(bad)
	t.Logf("lateFork before: %s", events)
	t.Logf("lateFork after: %s error=%v", indexTrace(t, m, r, x, y), push)
	if !errors.Is(push, actuator.ErrInsufficientBalance) || !strings.Contains(push.Error(), "block 2 tx 0") ||
		m.khaos.Contains(bid) || !reflect.DeepEqual(before, trcState(t, m)) || events != indexTrace(t, m, r, x, y) ||
		len(m.applied) != 1 || !bytes.Equal(m.applied[0].id, m.Head().ID) {
		t.Fatal("lost old session, leaked candidate effects or republished receipts")
	}
	if err := m.PushBlock(main); err != nil || indexTrace(t, m, r, x, y) != events {
		t.Fatalf("repeated canonical block: %v", err)
	}
}

func TestManagerLocalTxIDRejectedTipKeepsForkWindow(t *testing.T) {
	m, root, r := indexManager(t)
	g := m.Head().Block
	m.khaos = khaos.New(1)
	if err := m.khaos.Start(g); err != nil {
		t.Fatal(err)
	}
	if err := m.PushBlock(mkBlock(t, 1, root, 1000, indexTransfer(t, 1))); err != nil {
		t.Fatal(err)
	}
	err := m.PushBlock(mkBlock(t, 2, m.Head().ID, 2000, timedTransfer(t, addrA, addrC, 4_000_000)))
	if !errors.Is(err, actuator.ErrInsufficientBalance) || m.Head().Num != 1 || !m.khaos.Contains(root) || len(r.fees) != 1 {
		t.Fatalf("rejected tip pruned the prior window: parent retained=%t err=%v", m.khaos.Contains(root), err)
	}
	if err := m.PushBlock(mkBlock(t, 1, root, 1200, indexTransfer(t, 2))); err != nil {
		t.Fatalf("alternative from retained parent: %v", err)
	}
}
