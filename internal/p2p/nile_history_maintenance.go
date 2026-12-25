package p2p

// NileStopMaintenance is an operator pause, not a failed source attempt.
const NileStopMaintenance NileSourceStop = "maintenance_paused"

// PauseForMaintenance stops guarded history until an explicit Resume. It
// discards only unhanded work and leaves cooldowns and chain evidence in place.
// It does not close transport connections; retired credentials simply stop
// matching the coordinator. Use the existing serial, non-reentrant contract.
func (c *NileSourceCoordinator) PauseForMaintenance() error {
	if !c.guardHistory {
		return nileSyncReject(NileHistoryGuardRequired, NileIgnoreSyncMessage, "maintenance pause requires guarded history")
	}
	if c.historyHandoff != nil {
		return nileSyncReject(NileHistoryGuardPending, NileIgnoreSyncMessage, "guarded history has a retained handoff; use its existing recovery path")
	}
	if c.announcements != nil || c.announcementHandoff != nil {
		return nileSyncReject(NileSyncNoRequest, NileIgnoreSyncMessage, "announcement work has its own stop and recovery path")
	}
	if c.paused {
		if c.maintenancePaused() {
			return nil
		}
		return nileSyncReject(NileSyncNoRequest, NileIgnoreSyncMessage, "an existing pause must use its original recovery path")
	}
	// Do not drive the old deadline or inspect the view. Maintenance is a
	// local decision, even if the scheduler has not processed an expiry.
	switch {
	case c.sync.active != nil:
		c.retire(nileSourceStage(c.sync.active.phase), NileStopMaintenance, nil)
	case c.pending != nil:
		c.retire(NileSourceConnecting, NileStopMaintenance, nil)
	default:
		// No active source to attribute the stop to. Leave the rotation as-is.
		c.paused = true
		c.last = NileSourceOutcome{Kind: NileStopMaintenance, Stage: NileSourceUnscheduled}
	}
	return nil
}

func (c *NileSourceCoordinator) maintenancePaused() bool {
	return c.paused && c.last.Kind == NileStopMaintenance
}
