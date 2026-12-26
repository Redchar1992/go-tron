package bandwidth

import (
	"fmt"
	"math"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/block"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// ActivationTransactionSize is the v37 size predicate, not billable bandwidth.
// Ret is omitted and exactly 65 bytes per signature are discounted. Signature
// field framing and bytes beyond 65 are still counted. Admission owns signature
// validation; do not remove or rewrite raw data, signatures or ret here.
func ActivationTransactionSize(tx *core.Transaction) int64 {
	view := &core.Transaction{RawData: tx.GetRawData(), Signature: tx.GetSignature()}
	view.ProtoReflect().SetUnknown(tx.ProtoReflect().GetUnknown())
	return int64(proto.Size(view)) - 65*int64(len(view.Signature))
}

// ActivationTransactionSizeDiscountingPQ mirrors ActivationTransactionSize for
// chains with post-quantum signatures enabled (ALLOW_FN_DSA_512 / ALLOW_ML_DSA_44),
// where PQ signature payloads arrive in newer protobuf fields preserved in
// unknown fields and are discounted from MAX_CREATE_ACCOUNT_TX_SIZE just like
// the 65-byte ECDSA signatures in field 2.
func ActivationTransactionSizeDiscountingPQ(tx *core.Transaction) int64 {
	n := ActivationTransactionSize(tx)
	_, size, err := block.WalkNilePQ(tx, nil)
	if err != nil {
		return n
	}
	return n - int64(size)
}

// ActivationCharge reserves the weighted wire bytes from stake or burns the
// fixed fee. Free bandwidth cannot subsidize creation. Size stays unweighted.
func ActivationCharge(size int, rate, fixed int64, a *core.Account, now int64, p Params) (Charge, error) {
	if size < 0 || rate < 0 || fixed < 0 || (size > 0 && rate > int64(math.MaxInt)/int64(size)) {
		return Charge{}, fmt.Errorf("bandwidth: invalid activation pricing")
	}
	c, err := stakeCharge(int(int64(size)*rate), a, now, p)
	if err != nil {
		return Charge{}, err
	}
	c.Size = size
	if !c.fromStake {
		c.NetFee = fixed
	}
	return c, nil
}
