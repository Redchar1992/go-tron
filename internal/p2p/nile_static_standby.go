package p2p

import "strings"

// AddStaticStandby registers one locally preapproved static peer label while
// history scheduling is idle and all registered sources are still cooling.
// Like the initial peer list, the label must come from the trusted caller's
// configuration, never a wire message or discovery. This only appends to the
// current coordinator: Poll still owns selection, and Attach still validates
// the new connection and view. Use the same serial, non-reentrant contract.
func (c *NileSourceCoordinator) AddStaticStandby(peer string) error {
	if peer == "" || strings.TrimSpace(peer) != peer {
		return nileSyncReject(NileSyncInvalidPolicy, NileInspectLocalView, "static standby requires a nonblank label without surrounding whitespace")
	}
	if len(c.peers) == 0 || len(c.peers) >= nileMaxStaticSources {
		return nileSyncReject(NileSyncInvalidPolicy, NileInspectLocalView, "static standby requires an existing list with room below %d sources", nileMaxStaticSources)
	}
	for _, p := range c.peers {
		if p.peer == peer {
			return nileSyncReject(NileSyncInvalidPolicy, NileInspectLocalView, "static standby label is already registered")
		}
	}
	if c.paused || c.pending != nil || c.source != (NileSyncSource{}) || c.sync.active != nil ||
		c.announcements != nil || c.announcementHandoff != nil || c.historyHandoff != nil {
		return nileSyncReject(NileSyncNoRequest, NileIgnoreSyncMessage, "static standby requires idle, unpaused historical scheduling without a handoff")
	}
	now := c.sync.now()
	for _, p := range c.peers {
		if p.retry.IsZero() || !now.Before(p.retry) {
			return nileSyncReject(NileSyncNoRequest, NileIgnoreSyncMessage, "a registered source is eligible; use the existing rotation")
		}
	}
	c.peers = append(c.peers, nileStaticSource{peer: peer})
	return nil
}
