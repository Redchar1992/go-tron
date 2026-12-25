package nileobserve

import (
	"errors"
	"fmt"
	"io"
)

type handoverProgress struct {
	Before Header `json:"before"`
	After  Header `json:"after"`
	Delta  int64  `json:"height_delta"`
	Status string `json:"status"`
}

type handoverSource struct {
	Origin string `json:"origin"`
	handoverProgress
}

type unobservedRange struct {
	First int64 `json:"first"`
	Last  int64 `json:"last"`
	Count int64 `json:"count"`
}

// Handover compares two separately validated external recordings. It makes no
// claim of continuous observation, ancestry across gaps or local readiness.
type Handover struct {
	Schema                   string            `json:"schema"`
	Mode                     string            `json:"mode"`
	Network                  string            `json:"network"`
	Scope                    string            `json:"scope"`
	Ready                    bool              `json:"ready"`
	EarlierBatch             captureWindow     `json:"earlier_batch"`
	LaterBatch               captureWindow     `json:"later_batch"`
	Sources                  [2]handoverSource `json:"sources"`
	Common                   handoverProgress  `json:"common"`
	UnobservedBetweenBatches *unobservedRange  `json:"unobserved_between_batches"`
}

// ReplayNext compares two raw six-read captures without contacting either
// source or filling in unobserved heights.
func ReplayNext(earlier, later io.Reader) (*Handover, error) {
	var earlierWindow, laterWindow captureWindow
	old, err := replay(earlier, &earlierWindow)
	if err != nil {
		return nil, fmt.Errorf("earlier recording: %w", err)
	}
	next, err := replay(later, &laterWindow)
	if err != nil {
		return nil, fmt.Errorf("later recording: %w", err)
	}
	if !laterWindow.StartedAt.After(earlierWindow.FinishedAt) {
		return nil, errors.New("later recording must start after the earlier recording finished")
	}
	var sources [2]handoverSource
	for i, ref := range old.Reference {
		// Replay validates the fixed provider order in each capture.
		progress, err := compareProgress(ref.Solid, next.Reference[i].Solid)
		if err != nil {
			return nil, fmt.Errorf("source %d solid across batches: %w", i+1, err)
		}
		sources[i] = handoverSource{Origin: ref.Provider, handoverProgress: progress}
	}
	common, err := compareProgress(old.Reference[0].Checked, next.Reference[0].Checked)
	if err != nil {
		return nil, fmt.Errorf("common point across batches: %w", err)
	}

	// The rechecked common point in each batch equals its lower solid
	// header, by Replay. Compare all four cross-batch pairs, even those
	// from different providers or in the reverse height order.
	for i, a := range old.Reference {
		for j, b := range next.Reference {
			if err := compareVisibleHeaders(a.Solid, b.Solid); err != nil {
				return nil, fmt.Errorf("earlier source %d solid vs later source %d solid: %w", i+1, j+1, err)
			}
		}
	}

	out := &Handover{
		Schema: "gotron.nile.handover.v1", Mode: "replay-next", Network: "nile", Scope: scope, Ready: false,
		EarlierBatch: earlierWindow, LaterBatch: laterWindow, Sources: sources, Common: common,
	}
	oldTop := max(old.Reference[0].Solid.Height, old.Reference[1].Solid.Height)
	newBottom := common.After.Height
	// Heights are positive int64 values. Only add/subtract one inside
	// a strict gap, and never allocate or loop based on the difference.
	if newBottom > oldTop && newBottom-oldTop > 1 {
		out.UnobservedBetweenBatches = &unobservedRange{oldTop + 1, newBottom - 1, newBottom - oldTop - 1}
	}
	return out, nil
}

func compareProgress(before, after Header) (handoverProgress, error) {
	p := handoverProgress{Before: before, After: after, Delta: after.Height - before.Height}
	switch {
	case p.Delta < 0:
		return handoverProgress{}, errors.New("height regressed")
	case p.Delta == 0:
		if before != after {
			return handoverProgress{}, errors.New("same-height header conflict")
		}
		p.Status = "unchanged"
	default:
		p.Status = "advanced"
	}
	return p, nil
}

func compareVisibleHeaders(a, b Header) error {
	if a.Height == b.Height {
		if a != b {
			return errors.New("same-height header conflict")
		}
		return nil
	}
	if a.Height > b.Height {
		a, b = b, a
	}
	if a.TimestampMS >= b.TimestampMS {
		return errors.New("block timestamps are not strictly increasing with height")
	}
	if b.Height-a.Height == 1 && b.Parent != a.ID {
		return errors.New("direct parent does not match the adjacent header")
	}
	return nil
}
