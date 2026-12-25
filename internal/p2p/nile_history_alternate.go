package p2p

// ResumeHistoryWithAlternate allows one independent check of a different
// registered source after a guarded historical inventory used an earlier
// anchor. It neither accepts that anchor nor penalizes the previous source.
// Only an actually eligible alternate changes the rotation. Poll still owns
// the selection and the caller must attach a new, fully checked connection.
// Use the coordinator's existing serial, non-reentrant contract.
func (c *NileSourceCoordinator) ResumeHistoryWithAlternate() error {
	from := c.historyAnchorPause
	if !c.guardHistory || !c.paused || from.Connection == 0 ||
		c.last.Kind != NileStopLocal || c.last.Stage != NileSourceInventory || c.last.Source != from ||
		c.historyHandoff != nil || c.announcementHandoff != nil || c.announcements != nil ||
		c.pending != nil || c.source != (NileSyncSource{}) || c.sync.active != nil {
		return nileSyncReject(NileSyncNoRequest, NileIgnoreSyncMessage, "alternate history requires the current earlier-anchor pause")
	}
	if len(c.peers) > 1 {
		now := c.sync.now()
		for offset := 1; offset < len(c.peers); offset++ {
			slot := (c.selected + offset) % len(c.peers)
			p := c.peers[slot]
			if p.peer != from.Peer && !now.Before(p.retry) {
				c.next, c.paused = slot, false
				c.historyAnchorPause = NileSyncSource{}
				return nil
			}
		}
	}
	return nileSyncReject(NileSyncNoRequest, NileIgnoreSyncMessage, "no other registered source is eligible for an independent history check")
}
