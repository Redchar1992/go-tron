package p2p

const (
	NileFetchBadReceipt         NileSyncReason = "incorrect_batch_receipt"
	NileFetchInventoryExhausted NileSyncReason = "checked_inventory_exhausted"
	NileFetchLateBlock          NileSyncReason = "late_handed_block"

	NileNeedCheckedInventory NileAdmissionAction = "require_new_checked_inventory"
)

// NileFetchReceipt is an opaque local token for one successful batched
// handoff. Confirming it only signals capacity for another candidate batch,
// never execution, canonical acceptance or finality.
type NileFetchReceipt struct {
	ticket *nileFetchTicket
}

type nileFetchTicket struct {
	number int
}

// Only metadata from the checked inventory survives a batch handoff. It is
// never published as a mutable suffix or populated from caller-owned blocks.
type nileFetchSeries struct {
	ids       []PeerBlock
	origin    int64
	tail      NileChainPoint
	remaining int64
	limits    NileFetchLimits
	handed    int
	pending   *nileFetchTicket
}

func (f *nileFetchSeries) handoff(batch *nileFetchBatch) NileFetchReceipt {
	tail := batch.slots[len(batch.slots)-1]
	f.tail = NileChainPoint{Number: tail.Number, ID: tail.ID}
	f.handed += len(batch.slots)
	f.pending = &nileFetchTicket{number: batch.number}
	return NileFetchReceipt{ticket: f.pending}
}

func (f *nileFetchSeries) handedIndex(n int64) int {
	if f == nil || n <= f.origin || n-f.origin > int64(f.handed) {
		return -1
	}
	return int(n - f.origin - 1)
}

// ContinueFetch confirms receipt of the immediately preceding batch and that
// the caller can take more candidates. Only the untouched inventory suffix
// is eligible, at the original deadline. If none remains, the receipt closes
// the series; the peer's remaining count is not a list of IDs to fetch.
func (s *NileInitialSync) ContinueFetch(source NileSyncSource, receipt NileFetchReceipt) (*NileFetchRequest, error) {
	a, err := s.claimFetchReceipt(source, receipt)
	if err != nil {
		return nil, err
	}
	f := a.series
	var batch *nileFetchBatch
	var message []byte
	if f.handed == len(f.ids) {
		err = nileSyncReject(NileFetchInventoryExhausted, NileNeedCheckedInventory,
			"no more IDs in this inventory; peer reported %d beyond it", f.remaining)
	} else {
		suffix := &NileInitialFetchPlan{Anchor: f.tail, IDs: f.ids[f.handed:], Remaining: f.remaining}
		batch, message, err = newNileFetchBatch(suffix, f.limits)
	}
	if viewErr := a.recheckView(); viewErr != nil {
		err = viewErr
	}
	if err == nil {
		batch.number = f.pending.number + 1
		f.pending, a.fetch = nil, batch
	}
	if err := s.finish(a, nileSyncFetching, err); err != nil {
		return nil, err
	}
	return a.fetchRequest(batch, message), nil
}

// RejectFetchedBatch drops the remaining inventory for this handoff without
// authorizing another request. An old receipt cannot cancel a later handoff.
func (s *NileInitialSync) RejectFetchedBatch(source NileSyncSource, receipt NileFetchReceipt) error {
	a, err := s.claimFetchReceipt(source, receipt)
	if err != nil {
		return err
	}
	return s.finish(a, nileSyncRetired, nil)
}

func (s *NileInitialSync) claimFetchReceipt(source NileSyncSource, receipt NileFetchReceipt) (*nileSyncAttempt, error) {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	a, err := s.find(source, now)
	if err != nil {
		return nil, err
	}
	if a.phase != nileSyncAwaitingConsumer {
		return nil, nileSyncReject(NileSyncNoRequest, NileIgnoreSyncMessage, "no batched handoff awaiting consumer")
	}
	if receipt.ticket == nil || receipt.ticket != a.series.pending {
		return nil, nileSyncReject(NileFetchBadReceipt, NileIgnoreSyncMessage, "receipt is not for the current handoff")
	}
	a.phase = nileSyncTaking
	return a, nil
}
