package actuator

import (
	"crypto"
	"errors"
	"fmt"

	"github.com/pornin/go-fn-dsa/fndsa"
	"google.golang.org/protobuf/encoding/protowire"

	"github.com/Redchar1992/go-tron/internal/block"
	troncrypto "github.com/Redchar1992/go-tron/internal/crypto"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
)

func nilePQSigners(st *state.State, tx *core.Transaction, limit int64) ([][]byte, error) {
	var signers [][]byte
	var id []byte
	_, _, err := block.WalkNilePQ(tx, func(entry []byte) error {
		if int64(len(tx.Signature)+len(signers)) >= limit {
			return errors.New("too many Nile signatures")
		}
		if id == nil {
			id = TxID(tx)
		}
		key, err := verifyNilePQ(st, id, entry)
		if err != nil {
			return err
		}
		signers = append(signers, key)
		return nil
	})
	return signers, err
}

// NilePQWitness returns nil for the legacy channel. For a PQ witness the
// signed message is the full raw-header digest, before the height prefix.
func NilePQWitness(st *state.State, h *core.BlockHeader) ([]byte, error) {
	entry, err := block.NileWitnessPQ(h)
	if err != nil || entry == nil {
		return nil, err
	}
	digest, err := block.HeaderRawHash(h.GetRawData())
	if err != nil {
		return nil, err
	}
	return verifyNilePQ(st, digest, entry)
}

func verifyNilePQ(st *state.State, digest, entry []byte) ([]byte, error) {
	var scheme uint64
	var pk, sig []byte
	var seen [4]bool
	for len(entry) > 0 {
		num, kind, n := protowire.ConsumeTag(entry)
		if n < 0 || num < 1 || num > 3 || seen[num] {
			return nil, errors.New("malformed Nile PQ signature")
		}
		seen[num] = true
		entry = entry[n:]
		switch {
		case num == 1 && kind == protowire.VarintType:
			scheme, n = protowire.ConsumeVarint(entry)
		case num == 2 && kind == protowire.BytesType:
			pk, n = protowire.ConsumeBytes(entry)
		case num == 3 && kind == protowire.BytesType:
			sig, n = protowire.ConsumeBytes(entry)
		default:
			return nil, errors.New("wrong Nile PQ field type")
		}
		if n < 0 {
			return nil, protowire.ParseError(n)
		}
		entry = entry[n:]
	}
	if scheme != 1 {
		return nil, fmt.Errorf("unsupported Nile PQ scheme %d", scheme)
	}
	enabled, err := st.Properties.RequireInt64("ALLOW_FN_DSA_512")
	if err != nil {
		return nil, err
	}
	if enabled != 1 {
		return nil, errors.New("FN_DSA_512 is not enabled")
	}
	// TIP-899 transmits the bare public key and a headed compressed
	// signature. The library takes the equivalent fixed-size padded form.
	// A longer representation must never be truncated to fit.
	if len(pk) != 896 || len(sig) < 617 || len(sig) > 667 || sig[0] != 0x39 || sig[len(sig)-1] == 0 {
		return nil, errors.New("invalid Nile FN_DSA_512 encoding")
	}
	padded := make([]byte, fndsa.SignatureSize(9))
	if len(sig) > len(padded) {
		return nil, fmt.Errorf("unsupported FN_DSA_512 signature length %d", len(sig))
	}
	copy(padded, sig)
	// v0.2.0 exposes original Falcon verification with this identifier.
	// Each channel supplies its own 32-byte message.
	const originalFalcon crypto.Hash = 0xffffffff
	if !fndsa.Verify(append([]byte{0x09}, pk...), nil, originalFalcon, digest, padded) {
		return nil, errors.New("invalid Nile FN_DSA_512 signature")
	}
	return append([]byte{0x41}, troncrypto.Keccak256(pk)[12:]...), nil
}
