package block

import "encoding/binary"

// TIP-2935 constants in the version-37 HistoryBlockHashUtil. A proposal
// can collide at deployment: only BLOCK_HASH_HISTORY_INSTALLED enables writes.
const (
	HistoryWindow   = 8191
	HistoryAddress  = "410000f90827f1c53a10cb7a02335b175320002935"
	HistoryDeployer = "413462413af4609098e1e27a490f554f260213d685"
	HistoryRuntime  = "3373fffffffffffffffffffffffffffffffffffffffe14604657602036036042575f35600143038111604257611fff81430311604257611fff9006545f5260205ff35b5f5ffd5b5f35611fff60014303065500"
)

// HistorySlot takes the height of the ID being stored, NOT the executing
// block height. Unlike TAPOS the value is the complete 32-byte block ID.
func HistorySlot(height uint64) (slot [32]byte) {
	binary.BigEndian.PutUint64(slot[24:], height%HistoryWindow)
	return
}
