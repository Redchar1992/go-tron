package p2p

import (
	"bytes"
	"encoding/hex"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/block/txidentity"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

const (
	nileFetchInvData byte = 0x07
	nileBlockMessage byte = 0x02

	// The pinned Java sender caps fetches at 100 IDs and BlockMsgHandler
	// accepts up to BLOCK_SIZE+1000 payload bytes. Count the type byte too.
	nileFetchMaxBlocks     = 100
	nileFetchMaxBlockBytes = 2_001_001
	nileFetchMaxBatchBytes = 16 << 20 // local buffering ceiling
)

const (
	NileFetchSizeLimit    NileSyncReason = "block_fetch_size_limit"
	NileFetchInvalidBlock NileSyncReason = "invalid_block"
	NileFetchUnrequested  NileSyncReason = "unrequested_block_id"
	NileFetchWrongParent  NileSyncReason = "wrong_block_parent"
	NileFetchWrongRoot    NileSyncReason = "wrong_transaction_root"
	NileFetchDuplicate    NileSyncReason = "duplicate_block"
	NileFetchConflicting  NileSyncReason = "conflicting_duplicate_block"
	NileFetchIncomplete   NileSyncReason = "incomplete_block_batch"

	NileWaitForBlocks NileAdmissionAction = "wait_for_requested_blocks"
)

// NileFetchLimits are local limits (zero fields use the hard caps above).
// The requested prefix is also limited by MaxBatchBytes/MaxBlockBytes, so
// it fits even if every requested block uses its entire allowance.
type NileFetchLimits struct {
	MaxBlocks     int
	MaxBlockBytes int // per application message, including type byte
	MaxBatchBytes int // combined application bytes, including type bytes
}

type NileFetchRequest struct {
	Source             NileSyncSource
	ViewRevision       uint64
	Deadline           time.Time
	BatchNumber        int // local ordinal in batched mode, zero for one-shot
	Requested          int
	DeferredIDs        int    // advertised in this inventory but not requested
	InventoryRemaining int64  // peer's claim beyond this inventory, not progress
	Message            []byte // only this field is the deframed wire message
}

// NileFetchProgress only describes transient buffers, not chain progress.
type NileFetchProgress struct {
	Requested        int
	Received         int
	BufferedBytes    int
	AwaitingConsumer bool // a batched handoff occurred; no payloads are retained
}

type NileFetchedBlock struct {
	Number  int64
	ID      [block.HashLen]byte
	Payload []byte // intact, owned core.Block protobuf bytes, without type byte
}

// NileFetchedBatch carries ordered, structurally checked candidates, not
// admitted blocks. Signatures, execution, fork choice and persistence remain
// with the downstream consumer, which must confirm the source and revision.
type NileFetchedBatch struct {
	Source             NileSyncSource
	ViewRevision       uint64
	BatchNumber        int
	Receipt            NileFetchReceipt // local only, nonzero only in batched mode
	Anchor             NileChainPoint
	Blocks             []NileFetchedBlock
	DeferredIDs        int
	InventoryRemaining int64
}

type nileFetchBatch struct {
	anchor        NileChainPoint
	number        int
	slots         []NileFetchedBlock
	limits        NileFetchLimits
	deferred      int
	remaining     int64
	received      int
	bufferedBytes int
}

// BeginFetch claims the same one-time P03 handoff as TakePlan. It accepts no
// supplied plan or ID list. The exchange keeps the original connection,
// local view and absolute deadline across both stages.
func (s *NileInitialSync) BeginFetch(source NileSyncSource, limits NileFetchLimits) (*NileFetchRequest, error) {
	return s.beginFetch(source, limits, false)
}

// BeginBatchedFetch opts into subsequent batches from this checked inventory,
// with an explicit receipt at each handoff. Like BeginFetch it consumes the
// private P03 plan once; it cannot revive an old one-shot request.
func (s *NileInitialSync) BeginBatchedFetch(source NileSyncSource, limits NileFetchLimits) (*NileFetchRequest, error) {
	return s.beginFetch(source, limits, true)
}

func (s *NileInitialSync) beginFetch(source NileSyncSource, limits NileFetchLimits, batched bool) (*NileFetchRequest, error) {
	a, err := s.claim(source, nileSyncReady, nileSyncTaking)
	if err != nil {
		return nil, err
	}
	batch, message, err := newNileFetchBatch(a.plan, limits)
	if err == nil {
		err = a.recheckView()
	}
	if err == nil {
		if batched {
			a.series = &nileFetchSeries{
				ids: a.plan.IDs, origin: a.plan.Anchor.Number, tail: a.plan.Anchor,
				remaining: a.plan.Remaining, limits: batch.limits,
			}
			batch.number = 1
		}
		a.fetch, a.plan, a.summary = batch, nil, nil
	}
	if err := s.finish(a, nileSyncFetching, err); err != nil {
		return nil, err
	}
	return a.fetchRequest(batch, message), nil
}

func (a *nileSyncAttempt) fetchRequest(batch *nileFetchBatch, message []byte) *NileFetchRequest {
	return &NileFetchRequest{
		Source: a.source, ViewRevision: a.local.Revision, Deadline: a.deadline, BatchNumber: batch.number,
		Requested: len(batch.slots), DeferredIDs: batch.deferred, InventoryRemaining: batch.remaining, Message: message,
	}
}

// ReceiveBlock handles one deframed BLOCK. Dispatch calls in receive order
// for a connection. Responses may arrive in any of the requested ID orders;
// each must link to the previous *requested* ID before it enters the buffer.
func (s *NileInitialSync) ReceiveBlock(source NileSyncSource, message []byte) error {
	a, err := s.claim(source, nileSyncFetching, nileSyncCheckingBlock)
	if err != nil {
		return err
	}
	slot, payload, duplicate, err := a.fetch.checkBlock(message, a.series)
	if viewErr := a.recheckView(); viewErr != nil {
		err = viewErr
	}
	if duplicate && err == nil {
		err = nileSyncReject(NileFetchDuplicate, NileIgnoreSyncMessage, "block already buffered")
	}
	if nonfatal, ok := err.(*NileInitialSyncError); ok &&
		(nonfatal.Reason == NileFetchDuplicate || nonfatal.Reason == NileFetchLateBlock) {
		if stateErr := s.finish(a, nileSyncFetching, nil); stateErr != nil {
			return stateErr
		}
		return err
	}
	if err != nil {
		return s.finish(a, nileSyncRetired, err)
	}

	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.find(source, now); err != nil {
		return err // timeout or source replacement during decoding
	}
	a.fetch.slots[slot].Payload = payload
	a.fetch.received++
	a.fetch.bufferedBytes += len(payload) + 1
	a.phase = nileSyncFetching
	if a.fetch.received == len(a.fetch.slots) {
		a.phase = nileSyncBlocksReady
	}
	return nil
}

// FetchProgress checks the deadline as well as reporting buffer sizes. The
// transport may call it at Deadline to release buffers even if no block arrives.
func (s *NileInitialSync) FetchProgress(source NileSyncSource) (NileFetchProgress, error) {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	a, err := s.find(source, now)
	if err != nil {
		return NileFetchProgress{}, err
	}
	switch a.phase {
	case nileSyncFetching, nileSyncCheckingBlock, nileSyncBlocksReady, nileSyncTakingBlocks:
		return NileFetchProgress{
			Requested: len(a.fetch.slots), Received: a.fetch.received, BufferedBytes: a.fetch.bufferedBytes,
		}, nil
	case nileSyncAwaitingConsumer:
		return NileFetchProgress{AwaitingConsumer: true}, nil
	default:
		return NileFetchProgress{}, nileSyncReject(NileSyncNoRequest, NileIgnoreSyncMessage, "no active block fetch")
	}
}

// TakeFetchedBlocks releases the complete prefix exactly once, after a final
// source, view and deadline check. Missing slots never leak a partial result.
func (s *NileInitialSync) TakeFetchedBlocks(source NileSyncSource) (*NileFetchedBatch, error) {
	a, err := s.claim(source, nileSyncBlocksReady, nileSyncTakingBlocks)
	if err != nil {
		return nil, err
	}
	if err := a.recheckView(); err != nil {
		return nil, s.finish(a, nileSyncRetired, err)
	}
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.find(source, now); err != nil {
		return nil, err // deadline or source changed during the final view check
	}
	batch := a.fetch
	out := &NileFetchedBatch{
		Source: source, ViewRevision: a.local.Revision, BatchNumber: batch.number,
		Anchor: batch.anchor, Blocks: batch.slots, DeferredIDs: batch.deferred, InventoryRemaining: batch.remaining,
	}
	if a.series != nil {
		out.Receipt = a.series.handoff(batch)
		a.phase = nileSyncAwaitingConsumer
	} else {
		s.active = nil
	}
	// Transfer the backing array to the caller at the phase transition.
	// The transport can keep the batch identity without retaining any blocks.
	batch.slots, a.fetch = nil, nil
	return out, nil
}

func newNileFetchBatch(plan *NileInitialFetchPlan, limits NileFetchLimits) (*nileFetchBatch, []byte, error) {
	if plan == nil || len(plan.IDs) == 0 {
		return nil, nil, nileReject(NileInvalidLocalView, NileInspectLocalView, "no checked inventory for initial fetch")
	}
	if limits.MaxBlocks == 0 {
		limits.MaxBlocks = nileFetchMaxBlocks
	}
	if limits.MaxBlockBytes == 0 {
		limits.MaxBlockBytes = nileFetchMaxBlockBytes
	}
	if limits.MaxBatchBytes == 0 {
		limits.MaxBatchBytes = nileFetchMaxBatchBytes
	}
	if limits.MaxBlocks < 1 || limits.MaxBlocks > nileFetchMaxBlocks ||
		limits.MaxBlockBytes < 2 || limits.MaxBlockBytes > nileFetchMaxBlockBytes ||
		limits.MaxBatchBytes < limits.MaxBlockBytes || limits.MaxBatchBytes > nileFetchMaxBatchBytes {
		return nil, nil, nileSyncReject(NileSyncInvalidPolicy, NileInspectLocalView, "invalid fetch count or byte budget")
	}

	count := min(len(plan.IDs), limits.MaxBlocks, limits.MaxBatchBytes/limits.MaxBlockBytes)
	batch := &nileFetchBatch{
		anchor: plan.Anchor, limits: limits, slots: make([]NileFetchedBlock, count),
		deferred: len(plan.IDs) - count, remaining: plan.Remaining,
	}
	inv := &core.Inventory{Type: core.Inventory_BLOCK, Ids: make([][]byte, 0, count)}
	for i, item := range plan.IDs[:count] {
		raw, err := hex.DecodeString(item.ID)
		if err != nil || len(raw) != block.HashLen || block.NumberFromID(raw) != item.Number ||
			item.Number <= plan.Anchor.Number || item.Number-plan.Anchor.Number != int64(i)+1 {
			return nil, nil, nileReject(NileInvalidLocalView, NileInspectLocalView, "inconsistent checked inventory at position %d", i)
		}
		batch.slots[i] = NileFetchedBlock{Number: item.Number, ID: [block.HashLen]byte(raw)}
		inv.Ids = append(inv.Ids, raw)
	}
	data, err := proto.Marshal(inv)
	if err != nil {
		return nil, nil, err
	}
	return batch, append([]byte{nileFetchInvData}, data...), nil
}

func (b *nileFetchBatch) checkBlock(message []byte, series *nileFetchSeries) (slot int, payload []byte, duplicate bool, err error) {
	reject := func(reason NileSyncReason, format string, args ...any) (int, []byte, bool, error) {
		return 0, nil, false, nileSyncReject(reason, NileSelectAnotherPeer, format, args...)
	}
	if len(message) > b.limits.MaxBlockBytes {
		return reject(NileFetchSizeLimit, "block message is %d bytes, limit %d", len(message), b.limits.MaxBlockBytes)
	}
	if len(message) < 2 || message[0] != nileBlockMessage {
		return reject(NileFetchInvalidBlock, "expected a deframed BLOCK message")
	}
	// Parse and verify the owned bytes. The packet buffer may be reused
	// immediately after ReceiveBlock returns.
	payload = bytes.Clone(message[1:])
	var decoded core.Block
	if err := (proto.UnmarshalOptions{RecursionLimit: 32}).Unmarshal(payload, &decoded); err != nil {
		return reject(NileFetchInvalidBlock, "decode BLOCK: %v", err)
	}
	h := decoded.GetBlockHeader().GetRawData()
	if h == nil || h.Number <= 0 || len(h.ParentHash) != block.HashLen || len(h.TxTrieRoot) != block.HashLen {
		return reject(NileFetchInvalidBlock, "missing or malformed block header, number, parent or root")
	}
	distance := h.Number - b.anchor.Number // checked non-negative heights
	if distance < 1 || distance > int64(len(b.slots)) {
		if prior := series.handedIndex(h.Number); prior >= 0 {
			id, err := block.ID(&decoded)
			if err != nil {
				return reject(NileFetchInvalidBlock, "read late block header ID: %v", err)
			}
			if hex.EncodeToString(id) == series.ids[prior].ID {
				return 0, nil, false, nileSyncReject(NileFetchLateBlock, NileIgnoreSyncMessage,
					"height %d ID %x was already handed off", h.Number, id)
			}
		}
		return reject(NileFetchUnrequested, "height %d was not requested in this batch", h.Number)
	}
	slot = int(distance - 1)
	id, err := block.ID(&decoded)
	if err != nil {
		return reject(NileFetchInvalidBlock, "read block header ID: %v", err)
	}
	want := b.slots[slot]
	if !bytes.Equal(id, want.ID[:]) {
		return reject(NileFetchUnrequested, "height %d ID %x differs from requested %x", h.Number, id, want.ID)
	}
	parent := b.anchor.ID
	if slot != 0 {
		parent = b.slots[slot-1].ID
	}
	if !bytes.Equal(h.ParentHash, parent[:]) {
		return reject(NileFetchWrongParent, "height %d parent %x differs from expected %x", h.Number, h.ParentHash, parent)
	}
	root, err := block.CalcTxTrieRoot(decoded.GetTransactions())
	if err != nil {
		return reject(NileFetchInvalidBlock, "compute transaction root: %v", err)
	}
	if !bytes.Equal(root, h.TxTrieRoot) {
		return reject(NileFetchWrongRoot, "height %d transaction root %x differs from header %x", h.Number, root, h.TxTrieRoot)
	}
	if want.Payload != nil {
		if bytes.Equal(want.Payload, payload) {
			return slot, nil, true, nil
		}
		return reject(NileFetchConflicting, "height %d repeated with different block bytes", h.Number)
	}
	if len(message) > b.limits.MaxBatchBytes-b.bufferedBytes {
		return reject(NileFetchSizeLimit, "block exceeds remaining batch byte budget")
	}
	// Full-message Merkle leaves do not establish distinct raw identities.
	// Keep all existing frame, root, duplicate-frame and budget precedence.
	if err := txidentity.CheckUnique(decoded.GetTransactions()); err != nil {
		return reject(NileFetchInvalidBlock, "height %d: %v", h.Number, err)
	}
	return slot, payload, false, nil
}
