package tvm

import (
	"errors"
	"math"
)

// v37 OperationActions.blockHashAction uses DataWord.intValueSafe, not
// truncation: any value above the positive Java int range saturates.
func opBlockHash(in *interpreter, sc *scope) error {
	word := sc.stack.peek(0)
	index := int64(math.MaxInt32)
	if word.IsUint64() && word.Uint64() <= math.MaxInt32 {
		index = int64(word.Uint64())
	}
	n := in.block.Number
	// Program.getBlockHash: [max(0, N-256), N). The height and window
	// check precede any history access, including in child frames.
	if index >= n || n-index > 256 {
		word.Clear()
		return nil
	}
	source, ok := in.evm.state.(interface {
		TVMBlockHash(height int64, pc int) ([32]byte, error)
	})
	if !ok {
		return errors.New("tvm: BLOCKHASH requires local ancestor history")
	}
	id, err := source.TVMBlockHash(index, sc.pc)
	if err != nil {
		return err
	}
	word.SetBytes(id[:])
	return nil
}
