package actuator

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"runtime"
	"sync"
	"sync/atomic"

	"github.com/Redchar1992/go-tron/internal/crypto"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
)

// BlockPermissions counts successful parent-state checks, not executions.
// An empty block has no permission inputs. A failed batch returns no report.
type BlockPermissions struct {
	Transactions       int   `json:"transactions"`
	Signatures         int   `json:"signatures"`
	Active             int   `json:"active"`
	Multisigned        int   `json:"multisigned"`
	TotalSignNum       int64 `json:"totalSignNum"`
	DuplicateByAddress bool  `json:"duplicateByAddress"`
}

// CheckBlockPermissions mirrors preValidateTransactionSign for a received
// block with an empty transaction pool. All transparent transactions see
// the same parent, including payers funded by an earlier tx in the block.
// Neither a prior replay nor a txID match can stand in for these signatures.
func CheckBlockPermissions(st *state.State, txs []*core.Transaction) (*BlockPermissions, error) {
	return checkBlockPermissions(st, txs, false)
}

// CheckNileBlockPermissions validates both signature channels against
// the same parent permissions. Never infer authorization from fee sizing.
func CheckNileBlockPermissions(st *state.State, txs []*core.Transaction) (*BlockPermissions, error) {
	return checkBlockPermissions(st, txs, true)
}

type precomputedSig struct {
	addr []byte
	err  error
}

// recoverBlockSignatures precomputes stateless secp256k1 transaction signer
// addresses across worker goroutines for larger blocks while keeping all state
// reads and permission validation strictly serial and deterministic.
func recoverBlockSignatures(txs []*core.Transaction, limit int64, strict bool) [][]precomputedSig {
	workers := runtime.GOMAXPROCS(0)
	if workers > 6 {
		workers = 6
	}
	if workers < 2 || len(txs) < 8 {
		return nil
	}
	out := make([][]precomputedSig, len(txs))
	var next atomic.Int64
	var wg sync.WaitGroup
	wg.Add(workers)
	for w := 0; w < workers; w++ {
		go func() {
			defer wg.Done()
			for {
				i := int(next.Add(1) - 1)
				if i >= len(txs) {
					return
				}
				tx := txs[i]
				if tx == nil || tx.GetRawData() == nil || len(tx.Signature) == 0 || int64(len(tx.Signature)) > limit {
					continue
				}
				hash := TxID(tx)
				row := make([]precomputedSig, len(tx.Signature))
				for j, sig := range tx.Signature {
					addr, err := crypto.RecoverConsensusAddress(hash, sig, strict)
					row[j] = precomputedSig{addr: addr, err: err}
				}
				out[i] = row
			}
		}()
	}
	wg.Wait()
	return out
}

func checkBlockPermissions(st *state.State, txs []*core.Transaction, nile bool) (*BlockPermissions, error) {
	if len(txs) == 0 {
		return &BlockPermissions{}, nil
	}
	limit, err := st.Properties.RequireInt64("TOTAL_SIGN_NUM")
	if err != nil {
		return nil, err
	}
	if limit < 1 || limit > math.MaxInt32 {
		return nil, fmt.Errorf("invalid TOTAL_SIGN_NUM %d", limit)
	}
	byAddress, err := st.Properties.DuplicateSignaturesByAddress()
	if err != nil {
		return nil, err
	}
	// Read once from the parent before starting workers. No verification
	// result is shared across blocks or a proposal activation/revocation.
	strict, err := st.Properties.AllowStrictECDSAValidation()
	if err != nil {
		return nil, err
	}
	for i, tx := range txs {
		for j, sig := range tx.GetSignature() {
			if len(sig) < 65 || strict && !crypto.ValidSignatureLength(len(sig)) {
				return nil, fmt.Errorf("tx %d: permission: signature %d: invalid length %d", i, j, len(sig))
			}
		}
	}
	precomputed := recoverBlockSignatures(txs, limit, strict)
	r := &BlockPermissions{TotalSignNum: limit, DuplicateByAddress: byAddress}
	for i, tx := range txs {
		var extra [][]byte
		if nile {
			extra, err = nilePQSigners(st, tx, limit)
			if err != nil {
				return nil, fmt.Errorf("tx %d: permission: %w", i, err)
			}
		}
		var sigs []precomputedSig
		if precomputed != nil {
			sigs = precomputed[i]
		}
		if err := checkParentPermission(st, tx, limit, byAddress, strict, extra, sigs); err != nil {
			return nil, fmt.Errorf("tx %d: permission: %w", i, err)
		}
		r.Transactions++
		count := len(tx.Signature) + len(extra)
		r.Signatures += count
		if count > 1 {
			r.Multisigned++
		}
		if tx.RawData.Contract[0].PermissionId != 0 {
			r.Active++
		}
	}
	return r, nil
}

func checkParentPermission(st *state.State, tx *core.Transaction, limit int64, byAddress, strict bool, extra [][]byte, precomputed []precomputedSig) error {
	count := len(tx.GetSignature()) + len(extra)
	if len(tx.GetRawData().GetContract()) != 1 || count == 0 || int64(count) > limit {
		return fmt.Errorf("expected one contract and 1..%d signatures", limit)
	}
	owner, err := TransactionOwner(tx)
	if err != nil {
		return err
	}
	if len(owner) != 21 || owner[0] != 0x41 {
		return errors.New("missing or unsupported transparent owner")
	}
	c := tx.RawData.Contract[0]
	id := c.PermissionId
	account, err := st.Accounts.Get(owner)
	var p *core.Permission
	switch {
	case errors.Is(err, db.ErrNotFound):
		// Only a known missing account gets these fallbacks. An uncaptured
		// portable read is an error, not an empty account.
		switch id {
		case 0:
			p = defaultOwnerPermission(owner)
		case 2:
			ops, e := st.Properties.DefaultActiveOperations()
			if e != nil {
				return e
			}
			p = &core.Permission{Id: 2, Type: core.Permission_Active, Operations: ops, Threshold: 1, Keys: []*core.Key{{Address: owner, Weight: 1}}}
		}
	case err != nil:
		return err
	case !bytes.Equal(account.Address, owner):
		return errors.New("payer account address mismatch")
	default:
		p = permissionByID(account, int(id))
	}
	if p == nil || p.Id != id {
		return fmt.Errorf("missing permission %d", id)
	}
	if id == 0 {
		if p.Type != core.Permission_Owner {
			return errors.New("invalid owner permission")
		}
	} else {
		if id < 2 || p.Type != core.Permission_Active {
			return fmt.Errorf("permission %d is not active", id)
		}
		bit := int(c.Type)
		if len(p.Operations) != 32 || bit < 0 || bit >= 256 || p.Operations[bit/8]&(1<<uint(bit%8)) == 0 {
			return fmt.Errorf("permission %d operations do not allow %v", id, c.Type)
		}
	}
	return checkKeyWeights(tx, p, byAddress, strict, extra, precomputed)
}

func checkKeyWeights(tx *core.Transaction, p *core.Permission, byAddress, strict bool, extra [][]byte, precomputed []precomputedSig) error {
	count := len(tx.Signature) + len(extra)
	if count > len(p.Keys) {
		return errors.New("more signatures than permission keys")
	}
	if p.Threshold <= 0 {
		return errors.New("invalid permission threshold")
	}
	seen := make(map[string]bool, count)
	var hash []byte
	var total int64
	for i := 0; i < count; i++ {
		var key, sig []byte
		if i < len(tx.Signature) {
			sig = tx.Signature[i]
			var err error
			if i < len(precomputed) && (precomputed[i].addr != nil || precomputed[i].err != nil) {
				key, err = precomputed[i].addr, precomputed[i].err
			} else {
				if hash == nil {
					hash = TxID(tx)
				}
				key, err = crypto.RecoverConsensusAddress(hash, sig, strict)
			}
			if err != nil {
				return fmt.Errorf("signature %d: %w", i, err)
			}
		} else {
			key = extra[i-len(tx.Signature)]
		}
		var weight int64
		for _, k := range p.Keys {
			if bytes.Equal(k.GetAddress(), key) {
				weight = k.GetWeight()
				break
			}
		}
		if weight <= 0 {
			return fmt.Errorf("signature %d has no positive key weight", i)
		}
		// Until VERSION_4_7_1, checkWeight deduplicated the compact signature
		// rather than the signer. Compare the bytes underlying its Base64 key.
		identity := string(key)
		if !byAddress && len(extra) == 0 {
			v := sig[64]
			if v < 27 {
				v += 27
			}
			var compact [65]byte
			compact[0] = v
			copy(compact[1:], sig[:64])
			identity = string(compact[:])
		}
		if seen[identity] {
			return fmt.Errorf("duplicate signature at %d", i)
		}
		seen[identity] = true
		if total > math.MaxInt64-weight {
			return errors.New("permission weight overflow")
		}
		total += weight
	}
	// Never short-circuit success: later keys must also be valid and unique.
	if total < p.Threshold {
		return fmt.Errorf("weight %d below threshold %d", total, p.Threshold)
	}
	return nil
}
