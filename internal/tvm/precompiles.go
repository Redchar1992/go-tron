package tvm

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"math"
	"math/big"

	"golang.org/x/crypto/ripemd160" //nolint:staticcheck // RIPEMD-160 is consensus-required
)

// errPrecompileFailure is the hard-failure returned by a precompile's Run on malformed input
// (e.g. an off-curve bn128 point or a wrong-length blake2F block). It fails the CALL and, per
// java-tron Program.callToPrecompiledAddress (refundEnergy(0) on a false result), consumes
// all forwarded energy — which runPrecompile already does on any Run error.
var errPrecompileFailure = errors.New("tvm: precompile failure")

// Precompile is a built-in contract executed natively instead of as bytecode. Run returns
// the output (nil with no error means "valid call, empty result", e.g. ecrecover on a bad
// signature); a non-nil error is a hard failure that fails the CALL and consumes the
// forwarded energy.
//
// Faithful to java-tron PrecompiledContracts: each contract exposes a fixed-or-input-
// derived energy cost and a Run. CONSENSUS-CRITICAL.
type Precompile interface {
	RequiredEnergy(input []byte) uint64
	Run(input []byte) ([]byte, error)
}

// configEnergy is an optional interface for precompiles whose energy cost depends on the
// active fork (VMConfig) — e.g. the bn128 contracts, repriced by allowTvmIstanbul. When a
// precompile implements it, runPrecompile prefers requiredEnergyCfg over RequiredEnergy.
type configEnergy interface {
	requiredEnergyCfg(input []byte, cfg VMConfig) uint64
}

// precompiles maps a TRON precompile address (21-byte, 0x41-prefixed) to its contract.
// Contracts with proposal-dependent execution are bound at lookup time.
var precompiles = func() map[string]Precompile {
	m := map[string]Precompile{
		string(precompileAddr(0x02)): sha256Hash{},
		string(precompileAddr(0x03)): tronRipemd160{}, // TRON: sha256(sha256(x)[:20]), NOT RIPEMD-160
		string(precompileAddr(0x04)): dataCopy{},
		string(precompileAddr(0x06)): bn128Add{},       // alt_bn128 G1 addition (EIP-196)
		string(precompileAddr(0x07)): bn128ScalarMul{}, // alt_bn128 G1 scalar-mul (EIP-196)
		string(precompileAddr(0x08)): bn128Pairing{},   // alt_bn128 pairing check (EIP-197)
	}
	return m
}()

// precompileAddr builds the 21-byte TRON address of a precompile from its numeric address
// value (0x41 prefix + the value big-endian in the low bytes). Matches wordToAddr applied
// to the 32-byte DataWord the VM compares against (last 20 bytes + 0x41 prefix).
func precompileAddr(v uint64) []byte {
	a := make([]byte, 21)
	a[0] = addrPrefix
	binary.BigEndian.PutUint64(a[13:21], v)
	return a
}

var shieldedContracts = map[string]Precompile{
	string(precompileAddr(0x1000001)): shieldedProof{energyVerifyMintProof, verifyMintProof},
	string(precompileAddr(0x1000002)): shieldedProof{energyVerifyTransferProof, verifyTransferProof},
	string(precompileAddr(0x1000003)): shieldedProof{energyVerifyBurnProof, verifyBurnProof},
	string(precompileAddr(0x1000004)): merkleHash{},
}

// Resolve the same proposal gates for CALL, STATICCALL and CALLTOKEN.
// Read a native proposal only when the corresponding address is reached,
// including in a constant call or a checkpoint with a limited read set.
func (evm *EVM) callPrecompile(to, caller []byte, pc int) (Precompile, error) {
	cfg := evm.cfg
	var err error
	switch {
	case shieldedContracts[string(to)] != nil:
		if src, ok := evm.state.(interface{ TVMShieldedTRC20(int) (bool, error) }); ok {
			cfg.AllowShieldedTRC20Transaction, err = src.TVMShieldedTRC20(pc)
		}
	case string(to) == string(precompileAddr(0x20003)) || string(to) == string(precompileAddr(0x20009)):
		if src, ok := evm.state.(interface{ TVMCompatibleEVM(bool) (bool, error) }); ok {
			cfg.Forward6364, err = src.TVMCompatibleEVM(cfg.Forward6364)
		}
	case string(to) == string(precompileAddr(0x05)) || string(to) == string(precompileAddr(0x0100)):
		if src, ok := evm.state.(interface{ TVMOsakaPrecompile(int) (bool, error) }); ok {
			cfg.AllowOsaka, err = src.TVMOsakaPrecompile(pc)
		}
	case string(to) == string(precompileAddr(0x01)) ||
		cfg.AllowSolidity059 && (string(to) == string(precompileAddr(0x09)) || string(to) == string(precompileAddr(0x0a))):
		if src, ok := evm.state.(interface {
			TVMSignatureConfig(int, bool, VMConfig) (VMConfig, error)
		}); ok {
			cfg, err = src.TVMSignatureConfig(pc, to[20] != 1, cfg)
		}
	}
	if err != nil {
		return nil, err
	}
	if contract := lookupPrecompile(to, cfg, evm.perm); contract != nil {
		return contract, nil
	}
	return lookupResourcePrecompile(evm.state, to, caller)
}

// lookupPrecompile returns the precompile at addr under the active fork config, or nil.
// Ungated contracts come from the static map; availability-gated ones are resolved here to
// match java-tron getContractForAddr's per-contract VMConfig guards:
//   - blake2F (0x20009): present once allowTvmCompatibleEvm activates (cfg.Forward6364).
//   - batchvalidatesign (0x09) / validatemultisign (0x0a): present once allowTvmSolidity059
//     activates (cfg.AllowSolidity059). validatemultisign is stateful, so it carries the
//     account-permission reader (nil for a bare EVM => it returns false).
func lookupPrecompile(addr []byte, cfg VMConfig, perm AccountPermissionReader) Precompile {
	if pc := precompiles[string(addr)]; pc != nil {
		return pc
	}
	switch string(addr) {
	case string(precompileAddr(0x01)):
		return ecrecover{strict: cfg.AllowStrictECDSAValidation}
	case string(precompileAddr(0x05)):
		return bigModExp{osaka: cfg.AllowOsaka}
	}
	if cfg.Forward6364 {
		switch string(addr) {
		case string(precompileAddr(0x20003)):
			return ethRipemd160{}
		case string(precompileAddr(0x20009)):
			return blake2F{}
		}
	}
	if cfg.AllowOsaka && string(addr) == string(precompileAddr(0x0100)) {
		return p256Verify{}
	}
	if cfg.AllowSolidity059 {
		switch string(addr) {
		case string(precompileAddr(0x09)):
			return batchValidateSign{cfg: cfg}
		case string(precompileAddr(0x0a)):
			return validateMultiSign{perm: perm, cfg: cfg}
		}
	}
	if cfg.AllowShieldedTRC20Transaction {
		return shieldedContracts[string(addr)]
	}
	return nil
}

// runPrecompile charges a precompile's energy against budget and runs it. A cost over
// budget or a Run error consumes the whole forwarded budget and fails the call. Fork-
// dependent contracts (bn128) price via configEnergy; the rest use RequiredEnergy.
func runPrecompile(pc Precompile, input []byte, budget uint64, cfg VMConfig) (out []byte, used uint64, err error) {
	var cost uint64
	if ce, ok := pc.(configEnergy); ok {
		cost = ce.requiredEnergyCfg(input, cfg)
	} else {
		cost = pc.RequiredEnergy(input)
	}
	if cost > budget {
		return nil, budget, ErrOutOfEnergy
	}
	out, err = pc.Run(input)
	if err != nil {
		return nil, budget, err
	}
	return out, cost, nil
}

// ---- energy helpers ----

// wordCount returns ceil(len/32) — the 32-byte word count used in linear cost formulas.
func wordCount(n int) uint64 { return (uint64(n) + 31) / 32 }

// ---- 0x04 identity (data copy) ----

type dataCopy struct{}

func (dataCopy) RequiredEnergy(in []byte) uint64 { return 15 + 3*wordCount(len(in)) }
func (dataCopy) Run(in []byte) ([]byte, error)   { return append([]byte(nil), in...), nil }

// ---- 0x02 sha256 ----

type sha256Hash struct{}

func (sha256Hash) RequiredEnergy(in []byte) uint64 { return 60 + 12*wordCount(len(in)) }
func (sha256Hash) Run(in []byte) ([]byte, error) {
	h := sha256.Sum256(in)
	return h[:], nil
}

// ---- 0x03 "ripempd160" — TRON DEVIATION: this is NOT RIPEMD-160. ----
// TRON's 0x03 computes sha256(sha256(input)[:20]); the real RIPEMD-160 lives at 0x20003
// (ethRipemd160). A contract expecting Ethereum's 0x03 behavior would diverge.

type tronRipemd160 struct{}

func (tronRipemd160) RequiredEnergy(in []byte) uint64 { return 600 + 120*wordCount(len(in)) }
func (tronRipemd160) Run(in []byte) ([]byte, error) {
	orig := sha256.Sum256(in)
	second := sha256.Sum256(orig[:20])
	return second[:], nil
}

// ---- 0x20003 ethRipemd160 — the real RIPEMD-160, output left-padded to 32 bytes. ----

type ethRipemd160 struct{}

func (ethRipemd160) RequiredEnergy(in []byte) uint64 { return 600 + 120*wordCount(len(in)) }
func (ethRipemd160) Run(in []byte) ([]byte, error) {
	h := ripemd160.New()
	h.Write(in)
	out := make([]byte, 32)
	copy(out[12:], h.Sum(nil))
	return out, nil
}

// ---- 0x05 modexp (big-integer modular exponentiation) ----

type bigModExp struct{ osaka bool }

// DataWord.intValueSafe saturates the entire 256-bit length to Integer.MAX_VALUE.
func modExpLengths(in []byte) (int, int, int) {
	var header [96]byte
	copy(header[:], in)
	return intValueSafe(header[:32]), intValueSafe(header[32:64]), intValueSafe(header[64:])
}

func (m bigModExp) Run(in []byte) ([]byte, error) {
	baseLen, expLen, modLen := modExpLengths(in)
	if m.osaka && max(baseLen, expLen, modLen) > 1024 {
		return nil, errPrecompileFailure
	}
	// Check the modulus before materializing a potentially long legacy exponent.
	modOff := 96 + baseLen + expLen
	var mod big.Int
	if modOff < len(in) {
		mod.SetBytes(rightPad(in, modOff, modLen))
	}
	if mod.Sign() == 0 {
		if m.osaka {
			return make([]byte, modLen), nil
		}
		return []byte{}, nil
	}
	base := new(big.Int).SetBytes(in[96 : 96+baseLen])
	exp := new(big.Int).SetBytes(in[96+baseLen : modOff])
	return base.Exp(base, exp, &mod).FillBytes(make([]byte, modLen)), nil
}

// Price even an oversized input before execution, using at most 32 exponent
// bytes. TIP-7823 is an execution failure, independent of TIP-7883 pricing.
func (m bigModExp) RequiredEnergy(in []byte) uint64 {
	baseLen, expLen, modLen := modExpLengths(in)
	head := new(big.Int).SetBytes(rightPad(in, 96+baseLen, min(expLen, 32)))
	highBit := uint64(max(head.BitLen()-1, 0))
	extra := uint64(max(expLen-32, 0))
	size := uint64(max(baseLen, modLen))
	if m.osaka {
		complexity := uint64(16)
		if size > 32 {
			words := (size + 7) / 8
			complexity = 2 * words * words
		}
		iterations := max(16*extra+highBit, 1)
		if complexity > math.MaxInt64/iterations {
			return math.MaxInt64
		}
		return max(500, complexity*iterations)
	}
	energy := new(big.Int).SetUint64(multComplexity(size))
	energy.Mul(energy, new(big.Int).SetUint64(max(8*extra+highBit, 1)))
	energy.Quo(energy, big.NewInt(20))
	if !energy.IsInt64() {
		return math.MaxInt64
	}
	return energy.Uint64()
}

// multComplexity is EIP-198's f(x): x^2 for x<=64, etc.
func multComplexity(x uint64) uint64 {
	switch {
	case x <= 64:
		return x * x
	case x <= 1024:
		return x*x/4 + 96*x - 3072
	default:
		return x*x/16 + 480*x - 199680
	}
}

// rightPad returns size bytes of src starting at off, zero-filling past the end.
func rightPad(src []byte, off, size int) []byte {
	out := make([]byte, size)
	if off < len(src) {
		copy(out, src[off:min(off+size, len(src))])
	}
	return out
}

// ecrecover (0x01) — secp256k1 public-key recovery. Implemented in M3.2c (needs a
// secp256k1 dependency); registered here so the address resolves.
type ecrecover struct{ strict bool }

func (ecrecover) RequiredEnergy([]byte) uint64    { return 3000 }
func (e ecrecover) Run(in []byte) ([]byte, error) { return e.recover(in) }
