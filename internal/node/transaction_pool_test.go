package node

import (
	"strings"
	"testing"
	"time"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/consensus"
	gotroncrypto "github.com/Redchar1992/go-tron/internal/crypto"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

func TestSignedTransactionQueuesAndWitnessIncludesIt(t *testing.T) {
	m, gid := feeManager(t, 2_000_000)
	signer, err := gotroncrypto.NewBlockSignerHex("0000000000000000000000000000000000000000000000000000000000000001")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.State().Accounts.Put(&core.Account{Address: signer.Address(), Balance: 2_000_000}); err != nil {
		t.Fatal(err)
	}
	if err := m.State().Accounts.Put(&core.Account{Address: addrB}); err != nil {
		t.Fatal(err)
	}
	tx := timedTransfer(t, signer.Address(), addrB, 100)
	txID := actuator.TxID(tx)
	signature, err := signer.Sign(txID)
	if err != nil {
		t.Fatal(err)
	}
	tx.Signature = [][]byte{signature}
	queuedID, err := m.PushTransaction(tx)
	if err != nil {
		t.Fatalf("PushTransaction: %v", err)
	}
	if string(queuedID) != string(txID) || len(m.PendingTransactions()) != 1 {
		t.Fatalf("queued id/pool = %x/%d, want %x/1", queuedID, len(m.PendingTransactions()), txID)
	}
	producer := consensus.NewProducer(m, consensus.ProducerConfig{
		Address:       []byte{0x41, 0x99},
		AllowUnsigned: true,
	})
	b, err := producer.ProduceOnce(time.UnixMilli(2000))
	if err != nil {
		t.Fatalf("ProduceOnce: %v", err)
	}
	if len(b.GetTransactions()) != 1 || len(m.PendingTransactions()) != 0 {
		t.Fatalf("produced txs/pool = %d/%d, want 1/0", len(b.GetTransactions()), len(m.PendingTransactions()))
	}
	if got := bal(t, m, signer.Address()); got >= 2_000_000 {
		t.Fatalf("sender balance = %d, transaction was not applied", got)
	}
	if got := bal(t, m, addrB); got != 100 {
		t.Fatalf("receiver balance = %d, want 100", got)
	}
	_ = gid
}

func TestPushTransactionRejectsInvalidSignature(t *testing.T) {
	m, _ := feeManager(t, 2_000_000)
	if err := m.State().Accounts.Put(&core.Account{Address: addrB}); err != nil {
		t.Fatal(err)
	}
	tx := transfer(t, addrA, addrB, 1)
	tx.Signature = [][]byte{make([]byte, 65)}
	if _, err := m.PushTransaction(tx); err == nil {
		t.Fatal("invalid signature was accepted")
	}
	if len(m.PendingTransactions()) != 0 {
		t.Fatal("invalid signature entered the pool")
	}
}

func TestPushTransactionRejectsExpiredAndOverlongLifetime(t *testing.T) {
	m, gid := feeManager(t, 2_000_000)
	if err := m.State().Accounts.Put(&core.Account{Address: addrB}); err != nil {
		t.Fatal(err)
	}
	if err := m.PushBlock(mkBlock(t, 1, gid, 1000)); err != nil {
		t.Fatal(err)
	}
	signer, err := gotroncrypto.NewBlockSignerHex("0000000000000000000000000000000000000000000000000000000000000001")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name       string
		expiration int64
		want       string
	}{
		{name: "expired", expiration: 900, want: "expired"},
		{name: "too-long", expiration: 1000 + maxTransactionLifetimeMs + 1, want: "24-hour"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx := transfer(t, signer.Address(), addrB, 1)
			tx.RawData.Expiration = tc.expiration
			sig, err := signer.Sign(actuator.TxID(tx))
			if err != nil {
				t.Fatal(err)
			}
			tx.Signature = [][]byte{sig}
			if _, err := m.PushTransaction(tx); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("PushTransaction error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestPendingTransactionsDropsExpiredEntries(t *testing.T) {
	m, gid := newManagerWithA(t)
	if err := m.PushBlock(mkBlock(t, 1, gid, 1000)); err != nil {
		t.Fatal(err)
	}
	m.txMu.Lock()
	m.pending["expired"] = &core.Transaction{RawData: &core.TransactionRaw{Expiration: 1000}}
	m.pending["live"] = &core.Transaction{RawData: &core.TransactionRaw{Expiration: 1001}}
	m.txMu.Unlock()
	if got := m.PendingTransactions(); len(got) != 1 || got[0].GetRawData().GetExpiration() != 1001 {
		t.Fatalf("pending after expiry = %d, want one live transaction", len(got))
	}
}
