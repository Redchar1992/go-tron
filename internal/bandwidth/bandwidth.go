// Package bandwidth models TRON's "net" (bandwidth) accounting for a transaction — the
// consensus quantity that determines whether a tx consumes free/staked bandwidth points
// or burns TRX.
//
// Before the TVM proposal the full transaction was billed. After activation,
// BandwidthProcessor removes committed results and reserves 64 bytes per ordinary
// contract. An account activation has distinct bandwidth and system fees.
package bandwidth

import (
	"fmt"

	"google.golang.org/protobuf/proto"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// Rate is TRON's TRANSACTION_FEE: sun burned per bandwidth byte when bandwidth is not
// covered by free/staked points (DynamicPropertiesStore default).
const Rate int64 = 10

// Size returns the full serialized size of a transaction in bytes — including the block-committed results (legacy pricing).
func Size(tx *core.Transaction) (int, error) {
	b, err := proto.Marshal(tx)
	if err != nil {
		return 0, err
	}
	return len(b), nil
}

// BurnFee returns the TRX (sun) burned for a transaction of the given byte size when its
// bandwidth is not covered by free/staked points.
func BurnFee(size int) int64 {
	return int64(size) * Rate
}

// BillableSize follows BandwidthProcessor.consume for the one-contract transactions
// supported by Manager. The result reservation applies to native and TVM calls, even
// before a block producer attaches ret. Never alter the signed block body.
func BillableSize(tx *core.Transaction, supportVM bool) (int, error) {
	if len(tx.GetRawData().GetContract()) != 1 || tx.RawData.Contract[0] == nil {
		return 0, fmt.Errorf("bandwidth: expected one contract")
	}
	if tx.RawData.Contract[0].Type == core.Transaction_Contract_ShieldedTransferContract {
		return 0, nil
	}
	if !supportVM {
		return Size(tx)
	}
	body := proto.Clone(tx).(*core.Transaction)
	body.Ret = nil
	return proto.Size(body) + 64, nil
}
