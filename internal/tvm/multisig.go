package tvm

import (
	"bytes"
	"encoding/binary"
	"math"

	"github.com/Redchar1992/go-tron/internal/crypto"
)

// TRON's multisig precompiles: batchvalidatesign (0x09) and validatemultisign (0x0a). Both
// are availability-gated on allowTvmSolidity059 (block version >= 9) and resolved in
// lookupPrecompile, not the static map. CONSENSUS-CRITICAL; faithful to java-tron
// PrecompiledContracts.BatchValidateSign / ValidateMultiSign.
//
// #94 selects fixed 65-byte slots. Osaka (#96) checks the outer shape
// before parsing. Strict ECDSA (#100) applies independently to recovery.

const (
	wordSize      = 32
	energyPerSign = 1500 // ENGERYPERSIGN: half of ecrecover's 3000
	batchMaxSize  = 16   // BatchValidateSign.MAX_SIZE
	multiSignMax  = 5    // ValidateMultiSign.MAX_SIZE
)

// PermissionKey is one weighted signer in an account permission (java-tron protocol.Key).
type PermissionKey struct {
	Address []byte // 21-byte 0x41 TRON address
	Weight  int64
}

// AccountPermissionReader resolves an account's multisig permission for the validatemultisign
// precompile (0x0a) — the go-tron analog of AccountCapsule.getPermissionById over the node's
// account store. ok=false means the account or the permission id does not exist, in which case
// the precompile returns false. The node adapter (internal/actuator) implements it; when no
// reader is wired (e.g. a bare EVM in a unit test) 0x0a also returns false.
type AccountPermissionReader interface {
	PermissionById(addr []byte, id int) (threshold int64, keys []PermissionKey, ok bool)
}

// ---- shared ABI / signature helpers (java-tron DataWord + PrecompiledContracts) ----

// parseWords splits data into 32-byte words, dropping any partial trailing word — matching
// DataWord.parseArray (len = data.length / WORD_SIZE, floor).
func parseWords(data []byte) [][]byte {
	n := len(data) / wordSize
	words := make([][]byte, n)
	for i := 0; i < n; i++ {
		words[i] = data[i*wordSize : (i+1)*wordSize]
	}
	return words
}

// intValueSafe mirrors DataWord.intValueSafe: the low 4 bytes as a signed int, or
// Integer.MAX_VALUE when the word occupies more than 4 bytes or the low int is negative.
func intValueSafe(w []byte) int {
	occupied := 0
	for i := 0; i < wordSize; i++ {
		if w[i] != 0 {
			occupied = wordSize - i
			break
		}
	}
	iv := int32(binary.BigEndian.Uint32(w[wordSize-4 : wordSize]))
	if occupied > 4 || iv < 0 {
		return math.MaxInt32
	}
	return int(iv)
}

// toTronAddress mirrors DataWord.toTronAddress: 0x41 prefix + the low 20 bytes of the word.
func toTronAddress(w []byte) []byte {
	addr := make([]byte, 21)
	addr[0] = addrPrefix
	copy(addr[1:], w[wordSize-20:wordSize])
	return addr
}

// equalAddressBytes mirrors DataWord.equalAddressByteArray: compare the last 20 bytes of each
// (so a 21-byte 0x41 address matches a 32-byte word that carries the address right-aligned).
func equalAddressBytes(a, b []byte) bool {
	if len(a) < 20 || len(b) < 20 {
		return false
	}
	return string(a[len(a)-20:]) == string(b[len(b)-20:])
}

// recoverTronAddr recovers the 21-byte 0x41 TRON address that signed hash, or nil on any
// malformed/invalid signature — matching PrecompiledContracts.recoverAddrBySign (sign =
// r||s||v, v normalised via +27 when < 27; empty result on failure).
func recoverTronAddr(sign, hash []byte) []byte {
	return crypto.RecoverTVMAddress(hash, sign, false)
}

// TIP-854 checks the total ABI length, not the offsets or signature count.
// Both contracts have five header words. Their items occupy six or five words.
func validSignatureABI(in []byte, itemWords int) bool {
	tail := len(in) - 5*wordSize
	return tail > 0 && tail%(itemWords*wordSize) == 0
}

// Keep the declared length for duplicate detection. The ABI permits zero
// padding beyond the input, but recovery only needs the first 65 bytes.
type abiSignature struct {
	data   []byte
	length int
}

func (s abiSignature) recover(hash []byte, strict bool) []byte {
	if s.length < 65 {
		return nil
	}
	var prefix [65]byte
	copy(prefix[:], s.data)
	return crypto.RecoverTVMAddress(hash, prefix[:], strict)
}

func signatureArray(words [][]byte, offset int, data []byte, limit int, fixed bool) ([]abiSignature, error) {
	if offset >= len(words) {
		return nil, errPrecompileFailure
	}
	n := intValueSafe(words[offset])
	// Fixed-slot contracts reject excessive counts before reading item offsets.
	if n > limit {
		return nil, nil
	}
	if n > len(words)-offset-1 {
		return nil, errPrecompileFailure
	}
	out := make([]abiSignature, n)
	for i := range out {
		pos := offset + 1 + intValueSafe(words[offset+i+1])/wordSize
		// Arrays.copyOfRange permits a zero-padded read starting exactly at EOF.
		if pos >= len(words) {
			return nil, errPrecompileFailure
		}
		length := 65
		if !fixed {
			length = intValueSafe(words[pos])
		}
		start := (pos + 1) * wordSize
		if length > math.MaxInt32-start {
			return nil, errPrecompileFailure
		}
		out[i] = abiSignature{data[start:min(len(data), start+length)], length}
	}
	return out, nil
}

// ---- 0x09 batchvalidatesign ----

// batchValidateSign verifies a batch of (signature, expected-address) pairs against one hash,
// returning a 32-byte word whose byte i is 1 iff signature i recovers to addresses[i].
type batchValidateSign struct{ cfg VMConfig }

func (batchValidateSign) RequiredEnergy(in []byte) uint64 {
	cnt := (int64(len(in))/wordSize - 5) / 6
	if cnt < 0 {
		return 0
	}
	return uint64(cnt) * energyPerSign
}

func (b batchValidateSign) Run(in []byte) (out []byte, err error) {
	if b.cfg.AllowOsaka && !validSignatureABI(in, 6) {
		return nil, errPrecompileFailure
	}
	res := make([]byte, wordSize)
	// java-tron catches any Throwable and returns a 32-byte zero word.
	defer func() {
		if recover() != nil {
			out, err = make([]byte, wordSize), nil
		}
	}()
	words := parseWords(in)
	if len(words) < 3 {
		return res, nil
	}
	hash := words[0]
	sigs, err := signatureArray(words, intValueSafe(words[1])/wordSize, in, batchMaxSize, b.cfg.AllowSelfdestructRestriction)
	if err != nil {
		return res, nil
	}
	cnt := len(sigs)
	off := intValueSafe(words[2]) / wordSize
	if cnt == 0 || off+cnt >= len(words) || intValueSafe(words[off]) != cnt {
		return res, nil
	}
	addrs := words[off+1 : off+1+cnt]
	for i := 0; i < cnt; i++ {
		if equalAddressBytes(addrs[i], sigs[i].recover(hash, b.cfg.AllowStrictECDSAValidation)) {
			res[i] = 1
		}
	}
	return res, nil
}

// ---- 0x0a validatemultisign ----

// validateMultiSign checks that the supplied signatures over sha256(address||permissionId||
// data) meet the account permission's weight threshold. It reads account-permission state via
// the AccountPermissionReader (nil => always false).
type validateMultiSign struct {
	perm AccountPermissionReader
	cfg  VMConfig
}

func (validateMultiSign) RequiredEnergy(in []byte) uint64 {
	cnt := (int64(len(in))/wordSize - 5) / 5
	if cnt < 0 {
		return 0
	}
	return uint64(cnt) * energyPerSign
}

func (v validateMultiSign) Run(in []byte) (out []byte, err error) {
	if v.cfg.AllowOsaka && !validSignatureABI(in, 5) {
		return nil, errPrecompileFailure
	}
	dataFalse := make([]byte, wordSize)
	defer func() {
		if recover() != nil {
			out, err = make([]byte, wordSize), nil
		}
	}()
	words := parseWords(in)
	fixed := v.cfg.AllowSelfdestructRestriction
	if len(words) < 4 {
		if fixed {
			return nil, errPrecompileFailure
		}
		return dataFalse, nil
	}
	address := toTronAddress(words[0])
	permissionID := intValueSafe(words[1])
	data := words[2]

	combine := make([]byte, 0, len(address)+4+len(data))
	combine = append(combine, address...)
	combine = append(combine, int32BE(permissionID)...)
	combine = append(combine, data...)
	hash := crypto.Sha256(combine)

	// ValidateMultiSign reads the fixed-slot count and offsets before its try/catch.
	sigs, err := signatureArray(words, intValueSafe(words[3])/wordSize, in, multiSignMax, fixed)
	if fixed && err != nil {
		return nil, err
	}
	if len(sigs) == 0 {
		return dataFalse, nil
	}
	if v.perm == nil {
		return dataFalse, nil
	}
	threshold, keys, ok := v.perm.PermissionById(address, permissionID)
	if !ok {
		return dataFalse, nil
	}

	var total int64
	// Repeated identical signatures count once. With at most five entries
	// compare the zero-padded bytes directly, without copying long suffixes.
	for i, sign := range sigs {
		recovered := sign.recover(hash, v.cfg.AllowStrictECDSAValidation)
		if recovered == nil {
			return dataFalse, nil
		}
		duplicate := false
		for _, prev := range sigs[:i] {
			if sign.length == prev.length && bytes.Equal(bytes.TrimRight(sign.data, "\x00"), bytes.TrimRight(prev.data, "\x00")) {
				duplicate = true
				break
			}
		}
		if duplicate {
			continue
		}
		weight := weightOf(keys, recovered)
		if weight == 0 {
			return dataFalse, nil
		}
		total += weight
	}
	if total >= threshold {
		res := make([]byte, wordSize)
		res[wordSize-1] = 1
		return res, nil
	}
	return dataFalse, nil
}

// weightOf mirrors TransactionCapsule.getWeight: the weight of the key whose address matches,
// or 0 if none (which fails the whole call).
func weightOf(keys []PermissionKey, addr []byte) int64 {
	if addr == nil {
		return 0
	}
	for _, k := range keys {
		if string(k.Address) == string(addr) {
			return k.Weight
		}
	}
	return 0
}

// int32BE is ByteArray.fromInt: a 4-byte big-endian encoding of the permission id.
func int32BE(v int) []byte {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], uint32(int32(v)))
	return b[:]
}
