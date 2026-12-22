package bandwidth

import (
	"errors"
	"fmt"

	"google.golang.org/protobuf/proto"

	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

const (
	maxResultContentBytes = 64 // MAX_RESULT_SIZE_IN_TX, for the supported single contract
	contractRetReserve    = 2  // MAX_CONTRACT_RESULT_SIZE
)

// ResultContext controls BandwidthProcessor's checks, not transaction envelope
// limits or the separate 64-byte TVM billing reservation.
type ResultContext uint8

const (
	ResultInBlock ResultContext = iota
	ResultPending
)

var ErrResultBudget = errors.New("transaction result exceeds bandwidth budget")

// ResultBudgetView checks the serialized contents of Result messages, excluding
// the repeated ret field tags and length prefixes. The returned transaction is
// for bandwidth pricing only: neither it nor its submessages may be mutated.
//
// For pending execution Manager.validateCommon removes redundant results before
// BandwidthProcessor sees them. For a block, the existing optimized count gate
// runs before this call; historical unoptimized blocks retain all results.
func ResultBudgetView(tx *core.Transaction, context ResultContext) (*core.Transaction, error) {
	contracts := tx.GetRawData().GetContract()
	if len(contracts) != 1 || contracts[0] == nil {
		return nil, fmt.Errorf("bandwidth: expected one contract")
	}
	results := tx.GetRet()
	switch context {
	case ResultPending:
		if len(results) > len(contracts) {
			results = results[:len(contracts)]
		}
	case ResultInBlock:
	default:
		return nil, fmt.Errorf("bandwidth: invalid transaction result context %d", context)
	}

	var content, withReserve int64
	for _, r := range results {
		n := int64(proto.Size(r))
		content += n
		if context == ResultPending {
			// Clearing just this proto3 enum removes precisely its encoded
			// field when nonzero. Keep unknown fields and the other result
			// fields in the size without editing or cloning the message.
			enumBytes := proto.Size(&core.Transaction_Result{ContractRet: r.GetContractRet()})
			withReserve += n - int64(enumBytes) + contractRetReserve
		}
	}
	if context == ResultPending && withReserve > maxResultContentBytes {
		return nil, fmt.Errorf("%w: with contractRet reserve %d bytes > %d", ErrResultBudget, withReserve, maxResultContentBytes)
	}
	if content > maxResultContentBytes {
		return nil, fmt.Errorf("%w: content %d bytes > %d", ErrResultBudget, content, maxResultContentBytes)
	}
	if len(results) == len(tx.GetRet()) {
		return tx, nil
	}
	// Only the pending legacy bandwidth size needs the narrowed result list;
	// keep the original transaction used by admission, execution and storage.
	view := &core.Transaction{RawData: tx.GetRawData(), Signature: tx.GetSignature(), Ret: results}
	view.ProtoReflect().SetUnknown(tx.ProtoReflect().GetUnknown())
	return view, nil
}
