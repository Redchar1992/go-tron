package p2p

import (
	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/block"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

const (
	// MessageTypes.INVENTORY, not BLOCK_INVENTORY or BLOCK_CHAIN_INVENTORY.
	nileBlockAnnouncement    byte = 0x06
	nileAnnouncementMaxIDs        = 32      // local admission cap, not negotiated
	nileAnnouncementMaxBytes      = 2 << 10 // deframed, including the type byte

	NileAnnouncementInvalid   NileSyncReason = "invalid_block_announcement"
	NileAnnouncementLimit     NileSyncReason = "announcement_limit"
	NileAnnouncementPacketDup NileSyncReason = "announcement_duplicate_in_packet"
	NileAnnouncementGap       NileSyncReason = "announcement_missing_history"
	NileAnnouncementConflict  NileSyncReason = "announcement_conflicting_id"
)

func decodeNileAnnouncement(message []byte, ceiling int64) ([]NileChainPoint, error) {
	if len(message) > nileAnnouncementMaxBytes {
		return nil, nileSyncReject(NileAnnouncementLimit, NileIgnoreSyncMessage, "announcement exceeds byte limit")
	}
	var inv core.Inventory
	if len(message) < 2 || message[0] != nileBlockAnnouncement ||
		(proto.UnmarshalOptions{RecursionLimit: 8}).Unmarshal(message[1:], &inv) != nil {
		return nil, nileSyncReject(NileAnnouncementInvalid, NileIgnoreSyncMessage, "expected a deframed Inventory")
	}
	switch inv.Type {
	case core.Inventory_TRX:
		return nil, nileSyncReject(NileSyncNoRequest, NileIgnoreSyncMessage, "transaction inventory is not a block announcement")
	case core.Inventory_BLOCK:
	default:
		return nil, nileSyncReject(NileAnnouncementInvalid, NileIgnoreSyncMessage, "unknown Inventory type")
	}
	if len(inv.Ids) == 0 || len(inv.Ids) > nileAnnouncementMaxIDs {
		return nil, nileSyncReject(NileAnnouncementLimit, NileIgnoreSyncMessage, "require 1..%d block IDs", nileAnnouncementMaxIDs)
	}
	points := make([]NileChainPoint, 0, len(inv.Ids))
	seen := make(map[[block.HashLen]byte]struct{}, len(inv.Ids))
	for _, raw := range inv.Ids {
		if len(raw) != block.HashLen {
			return nil, nileSyncReject(NileAnnouncementInvalid, NileIgnoreSyncMessage, "invalid announcement ID length")
		}
		id, number := [block.HashLen]byte(raw), block.NumberFromID(raw)
		if number < 0 || !nileLocalIDAt(id, number) {
			return nil, nileSyncReject(NileAnnouncementInvalid, NileIgnoreSyncMessage, "invalid announcement block number or genesis")
		}
		if number > ceiling {
			return nil, nileSyncReject(NileSyncHeightLimit, NileIgnoreSyncMessage, "announcement exceeds local height ceiling")
		}
		if _, duplicate := seen[id]; duplicate {
			return nil, nileSyncReject(NileAnnouncementPacketDup, NileIgnoreSyncMessage, "duplicate block ID in one announcement")
		}
		seen[id] = struct{}{}
		points = append(points, NileChainPoint{Number: number, ID: id})
	}
	return points, nil
}

func (w *nileAnnouncementWindow) canonicalID(number int64) ([block.HashLen]byte, error) {
	switch number {
	case w.local.Head.Number:
		return w.local.Head.ID, nil
	case w.local.Solid.Number:
		return w.local.Solid.ID, nil
	}
	id, found, err := w.view.CanonicalID(w.local.Revision, number)
	switch {
	case err != nil:
		return id, nileReadError("read announced canonical height", err)
	case !found:
		return id, nileReject(NileMissingHistory, NileInspectLocalView, "retained canonical ID at %d is missing", number)
	case !nileLocalIDAt(id, number):
		return id, nileReject(NileInvalidLocalView, NileInspectLocalView, "invalid canonical ID at %d", number)
	default:
		return id, nil
	}
}

type nileAnnouncementSelection struct {
	point    NileChainPoint // direct successor, or offending point for recovery
	followUp NileChainPoint
	recovery NileSyncReason
}

// An Inventory has no parent/anchor information. Only head+1 can be
// requested. In the limited path, a higher hint never substitutes for that
// ID or hides a conflict elsewhere in the same packet.
func (w *nileAnnouncementWindow) choose(points []NileChainPoint, deferAdjacent bool) (nileAnnouncementSelection, error) {
	var next, later, gap NileChainPoint
	for _, p := range points {
		switch {
		case p.Number < w.local.Lowest:
			continue // too old to use; no local read below the retained floor
		case p.Number <= w.local.Head.Number:
			id, err := w.canonicalID(p.Number)
			if err != nil {
				return nileAnnouncementSelection{}, err
			}
			if id != p.ID {
				return nileAnnouncementSelection{point: p, recovery: NileAnnouncementConflict}, nil
			}
		case deferAdjacent && p.Number-w.local.Head.Number == 2:
			if later.Number != 0 && later != p {
				return nileAnnouncementSelection{point: p, recovery: NileAnnouncementConflict}, nil
			}
			later = p
		case p.Number-w.local.Head.Number > 1:
			if !deferAdjacent {
				return nileAnnouncementSelection{point: p, recovery: NileAnnouncementGap}, nil
			}
			if gap.Number == 0 || p.Number < gap.Number {
				gap = p
			}
		default:
			if (next.Number != 0 && next != p) || (w.fetch != nil && w.fetch.point != p) {
				return nileAnnouncementSelection{point: p, recovery: NileAnnouncementConflict}, nil
			}
			next = p
		}
	}
	if gap.Number != 0 {
		return nileAnnouncementSelection{point: gap, recovery: NileAnnouncementGap}, nil
	}
	return nileAnnouncementSelection{point: next, followUp: later}, nil
}

func (c *NileSourceCoordinator) receiveAnnouncementMessage(source NileSyncSource, message []byte) (NileSourceMessages, error) {
	w := c.announcements
	out := NileSourceMessages{}
	peer, err := c.lookupAnnouncer(w, source)
	if err != nil {
		return out, err
	}
	if c.announcementHandoff != nil {
		if len(message) != 0 && message[0] == nileBlockAnnouncement {
			return out, nil // gossip cannot settle or replace a local handoff
		}
		return out, nileSyncReject(NileSyncNoRequest, NileIgnoreSyncMessage, "announcement consumer needs resolution")
	}
	if err := c.checkAnnouncementView(w); err != nil {
		return out, err
	}
	now := c.sync.now()
	if err := c.advanceBoundedRoundForSource(w, source, now); err != nil {
		return out, err
	}
	if err := w.checkIdleCutoff(now); err != nil {
		return out, err
	}
	var typ byte
	if len(message) > 0 {
		typ = message[0]
	}
	if !peer.helloDue.IsZero() {
		if !c.sync.now().Before(peer.helloDue) {
			return out, c.expireAnnouncer(source)
		}
		if typ == nileHelloMessage {
			return c.admitAnnouncer(w, peer, message)
		}
	} else {
		switch typ {
		case nileBlockAnnouncement:
			return c.receiveBlockAnnouncement(w, source, message)
		case nileBlockMessage:
			return c.receiveAnnouncedBlock(w, source, message)
		}
	}
	return out, nileSyncReject(NileSyncNoRequest, NileIgnoreSyncMessage, "not expected in the current announcement phase")
}

func (c *NileSourceCoordinator) receiveBlockAnnouncement(w *nileAnnouncementWindow, source NileSyncSource,
	message []byte) (NileSourceMessages, error) {
	out := NileSourceMessages{}
	points, err := decodeNileAnnouncement(message, c.opts.Sync.MaxHeight)
	if err != nil {
		return out, err
	}
	pending := w.protectedAnnouncedSuccessor(c.sync.now())
	selected, err := w.choose(points, pending != nil)
	if viewErr := c.checkAnnouncementView(w); viewErr != nil {
		return out, viewErr
	}
	if err != nil {
		c.leaveAnnouncements(source, NileStopLocal, err)
		return out, err
	}
	now := c.sync.now()
	if err := c.advanceBoundedRoundForSource(w, source, now); err != nil {
		return out, err
	}
	if selected.recovery != "" {
		return c.announcementHistory(w, source, selected.point, selected.recovery), nil
	}
	if selected.followUp.Number != 0 {
		// The view and source were rechecked after scanning the packet.
		// Recheck the slot too: timing out during the read cannot leave
		// a hint attached to a retired request or its eventual retry.
		if w.protectedAnnouncedSuccessor(now) != pending {
			return c.announcementHistory(w, source, selected.followUp, NileAnnouncementGap), nil
		}
		if pending.followUp.point.Number == 0 {
			pending.followUp = nileAnnouncementFollowUp{source: source, point: selected.followUp}
		}
	}
	p := selected.point
	if p.Number == 0 {
		if w.idle != nil && now.Before(w.idle.at) {
			w.idle.oldInventory = true
		}
		return out, nil
	}
	if w.fetch != nil {
		// choose already required the same complete ID. Retain no packet
		// or block bytes, and never extend the active request or this round.
		if w.round != nil && now.Before(w.round.until) {
			w.round.remember(source)
		}
		return out, nil
	}
	if round := w.round; round != nil {
		if !now.Before(round.until) {
			// Only this new, checked packet may begin a new round; polling
			// or claiming a retry cannot revive the expired evidence.
			w.round = nil
		} else {
			if p != round.point {
				return c.announcementHistory(w, source, p, NileAnnouncementConflict), nil
			}
			if round.offers[source.Peer].used {
				return out, nil // not even a new generation retries a used peer in this round
			}
			if w.recheckFirstRound || c.storedAnnouncer(w, now).Connection != 0 {
				round.remember(source)
				return out, nil // the limited path (or an already saved offer) needs an explicit retry
			}
		}
	}
	out.Fetch, err = c.issueAnnouncedFetch(w, source, p, now)
	return out, err
}

func (c *NileSourceCoordinator) announcementHistory(w *nileAnnouncementWindow, source NileSyncSource,
	p NileChainPoint, reason NileSyncReason) NileSourceMessages {
	r := &NileAnnouncementRecovery{Source: source, ViewRevision: w.local.Revision,
		LocalHead: w.local.Head, Announced: p, Reason: reason}
	c.leaveAnnouncements(source, NileStopAnnouncementHistory,
		nileSyncReject(reason, NileVerifyAncestor, "check history from the trusted local view"))
	c.next = c.announcementSourceSlot(source.Peer) // active members are configured
	return NileSourceMessages{History: r}
}

func (c *NileSourceCoordinator) announcedFetch(w *nileAnnouncementWindow, source NileSyncSource) (*nileAnnouncedFetch, error) {
	f := w.fetch
	if f == nil || f.batch == nil {
		return nil, nileSyncReject(NileSyncNoRequest, NileIgnoreSyncMessage, "no pending announced block")
	}
	if f.source != source {
		return nil, nileSyncReject(NileSyncWrongSource, NileIgnoreSyncMessage, "announced block was requested from a different connection")
	}
	now := c.sync.now()
	if err := c.checkBoundedRoundCutoff(w, now); err != nil {
		return nil, err
	}
	if !now.Before(f.until) {
		return nil, c.expireAnnouncer(source)
	}
	return f, nil
}

func (c *NileSourceCoordinator) receiveAnnouncedBlock(w *nileAnnouncementWindow, source NileSyncSource,
	message []byte) (NileSourceMessages, error) {
	out := NileSourceMessages{}
	f, err := c.announcedFetch(w, source)
	if err != nil {
		return out, err
	}
	slot, payload, duplicate, err := f.batch.checkBlock(message, nil)
	if viewErr := c.checkAnnouncementView(w); viewErr != nil {
		return out, viewErr
	}
	now := c.sync.now()
	if err := c.checkBoundedRoundCutoff(w, now); err != nil {
		return out, err
	}
	if !now.Before(f.until) {
		return out, c.expireAnnouncementWork(source)
	}
	if err != nil {
		if reject, ok := err.(*NileInitialSyncError); ok && reject.Reason == NileFetchWrongParent {
			return c.announcementHistory(w, source, f.point, reject.Reason), nil
		}
		_ = c.removeAnnouncer(source, NileStopSourceRejected, err)
		return out, err
	}
	if duplicate {
		return out, nileSyncReject(NileFetchDuplicate, NileIgnoreSyncMessage, "announced block already buffered")
	}
	f.batch.slots[slot].Payload = payload
	f.batch.received, f.batch.bufferedBytes = 1, len(message)
	w.round = nil // the response arrived; a slow consumer does not trigger peer failover
	return out, nil
}

func (c *NileSourceCoordinator) takeAnnouncedBatch(source NileSyncSource) (*NileFetchedBatch, error) {
	w := c.announcements
	if _, err := c.lookupAnnouncer(w, source); err != nil {
		return nil, err
	}
	if c.announcementHandoff != nil {
		return nil, nileSyncReject(NileSyncNoRequest, NileIgnoreSyncMessage, "announced block already handed off")
	}
	if err := c.checkAnnouncementView(w); err != nil {
		return nil, err
	}
	f, err := c.announcedFetch(w, source)
	if err != nil {
		return nil, err
	}
	if f.batch.received == 0 {
		return nil, nileSyncReject(NileFetchIncomplete, NileWaitForBlocks, "announced block has not arrived")
	}
	now := c.sync.now()
	if err := c.checkBufferedAnnouncementDeadline(w, now); err != nil {
		return nil, err
	}
	batch := &NileFetchedBatch{Source: source, ViewRevision: w.local.Revision,
		Anchor: w.local.Head, Blocks: f.batch.slots}
	c.announcementHandoff = newNileAnnouncementHandoff(w.local, source, f.point, now.Add(c.opts.Sync.Timeout), w.recheckFirstRound)
	w.fetch = nil // only metadata remains; no historical Continue receipt
	local := w.local
	c.announcedFrom = &local
	return batch, nil
}
