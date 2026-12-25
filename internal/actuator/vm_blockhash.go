package actuator

import (
	"errors"
	"fmt"

	"github.com/Redchar1992/go-tron/internal/block"
)

// A historical input failure is not a chargeable VM exception. Retain it
// outside revocable frame state even if a parent catches the CALL failure.
func (s *vmExecutionState) TVMBlockHash(height int64, pc int) ([32]byte, error) {
	var id [32]byte
	var empty bool
	var err error
	if read := s.ctx.Block.AncestorID; read == nil {
		err = errors.New("no local ancestor view")
	} else {
		id, empty, err = read(height)
	}
	if err == nil {
		if empty && id == [32]byte{} {
			return id, nil // Program.getBlockHash: explicit null capsule
		}
		if !empty && id != [32]byte{} && block.NumberFromID(id[:]) == height {
			return id, nil
		}
		err = errors.New("inconsistent ancestor evidence")
	}
	return [32]byte{}, s.failInput(fmt.Sprintf("BLOCKHASH pc=%d height=%d", pc, height), err)
}
