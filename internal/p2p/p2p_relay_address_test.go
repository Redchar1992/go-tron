package p2p_test

import (
	"bytes"
	"strings"
	"testing"

	"google.golang.org/protobuf/types/known/anypb"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
)

const relayFixtureSenderBalance = 1_000

func relayFixtureRecipient() []byte {
	return []byte{0: 0x41, 20: 0x02}
}

func seedRelayFixtureAccounts(t *testing.T, st *state.State, owner, recipient []byte) {
	t.Helper()
	if bytes.Equal(owner, recipient) {
		t.Fatal("relay fixture uses a self-transfer")
	}
	for _, acc := range []*core.Account{
		{Address: owner, Balance: relayFixtureSenderBalance},
		{Address: recipient},
	} {
		if err := st.Accounts.Put(acc); err != nil {
			t.Fatal(err)
		}
	}
}

func relayFixtureTransfer(t *testing.T, owner, recipient []byte, amount int64) *core.Transaction {
	t.Helper()
	param, err := anypb.New(&core.TransferContract{OwnerAddress: owner, ToAddress: recipient, Amount: amount})
	if err != nil {
		t.Fatal(err)
	}
	return &core.Transaction{RawData: &core.TransactionRaw{Contract: []*core.Transaction_Contract{{
		Type: core.Transaction_Contract_TransferContract, Parameter: param,
	}}}}
}

func wantRelayFixtureBalance(t *testing.T, st *state.State, address []byte, want int64) {
	t.Helper()
	account, err := st.Accounts.Get(address)
	if err != nil || !bytes.Equal(account.GetAddress(), address) || account.GetBalance() != want {
		t.Fatalf("fixture account %x: balance=%d, want %d, err=%v", address, account.GetBalance(), want, err)
	}
}

func TestRelayTransferFixtureAddressOffline(t *testing.T) {
	owner := []byte{0: 0x41, 20: 0x01}
	recipient := relayFixtureRecipient()
	initial := relayFixtureTransfer(t, owner, recipient, 1)
	live := relayFixtureTransfer(t, owner, recipient, 2)
	if bytes.Equal(actuator.TxID(initial), actuator.TxID(live)) {
		t.Fatal("relay fixture transfers must be distinct transactions")
	}

	// Manager pre-execution routes native transfers through actuator.Apply.
	// Run that stage on memory only; neither transaction has a signature.
	for _, tc := range []struct {
		name   string
		tx     *core.Transaction
		amount int64
	}{
		{"initial", initial, 1},
		{"later_amount", live, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := state.New(db.NewDatabase(db.NewMemKV()))
			seedRelayFixtureAccounts(t, st, owner, recipient)
			if res, err := actuator.Apply(st, tc.tx, actuator.BlockContext{}); err != nil || res.Unhandled != 0 {
				t.Fatalf("apply unsigned relay fixture: %v (unhandled=%d)", err, res.Unhandled)
			}
			wantRelayFixtureBalance(t, st, owner, relayFixtureSenderBalance-tc.amount)
			wantRelayFixtureBalance(t, st, recipient, tc.amount)
			t.Logf("recipient=%x accepted, sender=%d recipient_balance=%d",
				recipient, relayFixtureSenderBalance-tc.amount, tc.amount)
		})
	}

	t.Run("two_byte_recipient_rejected_even_if_seeded", func(t *testing.T) {
		short := []byte{0x41, 0x02}
		st := state.New(db.NewDatabase(db.NewMemKV()))
		seedRelayFixtureAccounts(t, st, owner, short)
		tx := relayFixtureTransfer(t, owner, short, 1)
		_, err := actuator.Apply(st, tx, actuator.BlockContext{})
		if err == nil || !strings.Contains(err.Error(), "TransferContract invalid to address: want 21 bytes, got 2") {
			t.Fatalf("two-byte recipient validation: %v", err)
		}
		wantRelayFixtureBalance(t, st, owner, relayFixtureSenderBalance)
		wantRelayFixtureBalance(t, st, short, 0)
		t.Logf("recipient=%x rejected without balance changes: %v", short, err)
	})
}
