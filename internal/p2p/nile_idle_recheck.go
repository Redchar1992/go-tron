package p2p

import (
	"fmt"
	"time"
)

const (
	NileStopAnnouncementIdleRecheck NileSourceStop = "no_successor_announcement_recheck"
	NileAnnouncementIdleDue         NileSyncReason = "announcement_idle_observation_due"
)

type NileAnnouncementIdleReason string

const (
	NileIdleNeverAttached NileAnnouncementIdleReason = "no_connection_attached"
	NileIdleAllRetired    NileAnnouncementIdleReason = "all_connections_retired"
	NileIdleWaitingHello  NileAnnouncementIdleReason = "no_admitted_source_yet"
	NileIdleNoSuccessor   NileAnnouncementIdleReason = "admitted_without_successor"
	NileIdlePingOnly      NileAnnouncementIdleReason = "ping_seen_without_successor"
)

// NileAnnouncementIdleRecheck is the local diagnostic in Poll().Last.Err.
// It describes observations, not peer fault, height lag, or readiness.
// The window is retired. Resume allows the usual selection and a fresh
// Attach, which must reacquire the trusted view before historical admission.
type NileAnnouncementIdleRecheck struct {
	Reason           NileAnnouncementIdleReason
	Local            NileChainSnapshot
	StartedAt        time.Time
	CheckAt          time.Time
	ObservedAt       time.Time
	Admitted         int
	AwaitingHello    int
	PingSeen         bool
	OldInventorySeen bool
	Next             NileAdmissionAction
}

func (r NileAnnouncementIdleRecheck) Error() string {
	return fmt.Sprintf("announcement window has no successor evidence (%s); recheck with a fresh history exchange", r.Reason)
}

type nileAnnouncementIdleWatch struct {
	started, at  time.Time
	attached     bool
	pingSeen     bool
	oldInventory bool
}

// StartAnnouncementsWithIdleRecheck opts one window into a bounded local
// observation before its first next-block request. Poll reports the earliest
// applicable timer. Attaching, receiving control traffic or hearing known
// IDs never postpones this deadline. The idle timer does not rearm itself.
// After independent verification of a handoff from a limited live window,
// this entry continues with the same bounded recovery policy on a fresh view
// and connections. Standalone windows keep their original request policy.
func (c *NileSourceCoordinator) StartAnnouncementsWithIdleRecheck(wait time.Duration) error {
	if wait <= 0 {
		return nileSyncReject(NileSyncInvalidPolicy, NileInspectLocalView, "announcement idle recheck requires a positive local interval")
	}
	return c.startAnnouncements(wait)
}

// A late frame cannot win over the observation cutoff merely by reaching
// the caller before its next Poll. Only Poll publishes the recheck outcome.
func (w *nileAnnouncementWindow) checkIdleCutoff(now time.Time) error {
	if w.idle != nil && !now.Before(w.idle.at) {
		return nileSyncReject(NileAnnouncementIdleDue, NileIgnoreSyncMessage, "announcement observation ended; poll for the local history recheck")
	}
	return nil
}

func (c *NileSourceCoordinator) stopIdleAnnouncementWindow(w *nileAnnouncementWindow, now time.Time) {
	watch := w.idle
	r := NileAnnouncementIdleRecheck{Local: w.local, StartedAt: watch.started, CheckAt: watch.at,
		ObservedAt: now, PingSeen: watch.pingSeen, OldInventorySeen: watch.oldInventory, Next: NileVerifyAncestor}
	for _, p := range w.peers {
		if p.helloDue.IsZero() {
			r.Admitted++
		} else {
			r.AwaitingHello++
		}
	}
	switch {
	case !watch.attached:
		r.Reason = NileIdleNeverAttached
	case len(w.peers) == 0:
		r.Reason = NileIdleAllRetired
	case r.Admitted == 0:
		r.Reason = NileIdleWaitingHello
	case r.PingSeen:
		r.Reason = NileIdlePingOnly
	default:
		r.Reason = NileIdleNoSuccessor
	}
	c.leaveAnnouncements(NileSyncSource{}, NileStopAnnouncementIdleRecheck, r)
}
