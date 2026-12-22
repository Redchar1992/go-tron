package node

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"testing"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/bandwidth"
	"github.com/Redchar1992/go-tron/internal/config"
	"github.com/Redchar1992/go-tron/internal/db"
	"github.com/Redchar1992/go-tron/internal/state"
)

func unopenedLedger(t *testing.T, cfg *config.Config) *Node {
	t.Helper()
	return &Node{cfg: cfg, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

// Raw startup phases without publishing a Node backend or starting services.
func bootPhaseLedger(t *testing.T, store db.KV) (*Node, *indexEvents) {
	t.Helper()
	n := unopenedLedger(t, &config.Config{})
	n.committed, n.database = store, db.NewDatabase(store)
	n.manager = NewManager(n.database, 0)
	log := new(indexEvents)
	n.manager.SetFeeReceiptSink(func(n int64, fees []bandwidth.Receipt) {
		log.batches = append(log.batches, n)
		log.fees = append(log.fees, fees...)
	})
	n.manager.SetReceiptSink(func(_ int64, rows []*actuator.Receipt) { log.vm = append(log.vm, rows...) })
	return n, log
}

func bootstrapRow(t *testing.T, store db.KV, key []byte) string {
	t.Helper()
	raw, err := store.Get(key)
	if errors.Is(err, db.ErrNotFound) {
		return "-"
	}
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%x", raw)
}

func TestCommittedHeadStartupMatrix(t *testing.T) {
	for _, mode := range []string{
		"genesis", "healthy", "missing-head", "old-head", "bad-tip",
		"tip-behind", "truncated-tip", "malformed-head", "restored",
	} {
		t.Run(mode, func(t *testing.T) {
			store := db.NewMemKV()
			journalSeed(t, store, 0)
			live, _ := journalOpen(t, store)
			root := live.manager.Head()
			rootHead, err := store.Get(chainHeadKey)
			if err != nil {
				t.Fatal(err)
			}
			tx := indexTransfer(t, 1)
			if mode != "genesis" {
				journalPush(t, live, mkBlock(t, 1, root.ID, 3000, tx))
				if err := live.checkpointJournal(); err != nil {
					t.Fatal(err)
				}
			}
			intended := live.manager.Head()
			rightHead, err := store.Get(chainHeadKey)
			if err != nil {
				t.Fatal(err)
			}
			tipKey := []byte(localTxIndexTip)
			switch mode {
			case "missing-head":
				journalDel(t, store, chainHeadKey)
			case "old-head":
				journalSet(t, store, chainHeadKey, rootHead)
			case "bad-tip":
				raw := bytes.Clone(intended.ID)
				raw[len(raw)-1] ^= 1
				journalSet(t, store, tipKey, raw)
			case "tip-behind":
				journalSet(t, store, tipKey, root.ID)
			case "truncated-tip":
				journalSet(t, store, tipKey, intended.ID[:31])
			case "malformed-head":
				journalSet(t, store, chainHeadKey, []byte{255})
			case "restored":
				journalSet(t, store, chainHeadKey, rootHead)
				journalSet(t, store, chainHeadKey, rightHead)
			}
			frozen := journalScan(t, store, nil)
			cold, r := bootPhaseLedger(t, store)
			err = cold.bootstrapChain()
			if err == nil {
				err = cold.recoverJournal()
			}
			headID, height := "-", int64(-1)
			if h := cold.manager.Head(); h != nil {
				headID, height = fmt.Sprintf("%x", h.ID), h.Num
			}
			key, e := state.TransactionIndexKey(actuator.TxID(tx))
			if e != nil {
				t.Fatal(e)
			}
			c := bal(t, cold.manager, addrC) // private readback, not a published backend
			unchanged := reflect.DeepEqual(frozen, journalScan(t, store, nil))
			t.Logf("matrix=%s intended=%d expectedID=%x boot=%d bootID=%s A=%s C=%s balanceC=%d coverage=%s txi=%s fees=%d vm=%d unchanged=%t err=%v",
				mode, intended.Num, intended.ID, height, headID, bootstrapRow(t, store, append([]byte("a/"), addrA...)),
				bootstrapRow(t, store, append([]byte("a/"), addrC...)), c, bootstrapRow(t, store, tipKey), bootstrapRow(t, store, key),
				len(r.fees), len(r.vm), unchanged, err)
			if !unchanged || len(r.fees) != 0 || len(r.vm) != 0 || cold.manager.db.Depth() != 0 {
				t.Fatal("cold load wrote the store or delivered a receipt")
			}
			ok := mode == "healthy" || mode == "genesis" || mode == "restored"
			if ok {
				if err != nil || height != intended.Num || headID != fmt.Sprintf("%x", intended.ID) || c != 7+40*intended.Num {
					t.Fatalf("valid reopen rejected: %v", err)
				}
			} else if err == nil || height != -1 {
				t.Fatalf("incoherent committed state reached block view: %v", err)
			}
		})
	}
}
