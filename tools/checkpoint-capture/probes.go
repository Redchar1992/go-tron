//go:build linux || darwin

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"

	"github.com/Redchar1992/go-tron/internal/checkpoint"
	"github.com/Redchar1992/go-tron/internal/node"
)

// These are intentionally only the admission / inventory reads. Export is
// opt-in; neither this marker nor the two probes are execution evidence.
func publishProbes(ctx context.Context, dir string, r *handoffReport) error {
	if err := recheckProbes(ctx, dir, r); err != nil {
		return err
	}
	r.Exported = true
	raw, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, ".handoff.pending")
	if err := os.WriteFile(tmp, append(raw, '\n'), 0400); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, "handoff.json"))
}

func recheckProbes(ctx context.Context, dir string, r *handoffReport) (err error) {
	if r.Probe == nil || r.Plan.Network != "mainnet" || r.GenesisID != checkpoint.MainnetGenesis {
		return errors.New("invalid mainnet probe report")
	}
	signer, err := r.Plan.signer()
	if err != nil {
		return err
	}
	expected := *r.Probe
	var sources [2]*checkpoint.Snapshot
	for i, tip := range []*node.TipProbe{&expected.Parent, &expected.Child} {
		inv := tip.Inventory
		if inv == nil || inv.Format != "leveldb" || inv.ReadSetSHA256 != "" || !validDigest(inv.ObservedSHA256) {
			return errors.New("missing native probe digest")
		}
		name := filepath.Join(dir, inv.ObservedSHA256+".readset.json.gz")
		st, e := os.Lstat(name)
		if e != nil {
			return e
		}
		if !st.Mode().IsRegular() {
			return fmt.Errorf("expected regular probe: %s", name)
		}
		want := []checkpoint.Anchor{r.Plan.Parent, r.Plan.Child}[i]
		s, e := checkpoint.Open(name, want)
		if e != nil {
			return e
		}
		defer func() { err = errors.Join(err, s.Close()) }()
		sources[i] = s
		portable := *inv
		portable.Format, portable.ReadSetSHA256 = "readset", inv.ObservedSHA256
		tip.Inventory = &portable
	}
	got, err := node.ProbeCheckpointPair(sources[0], sources[1], signer)
	if err != nil {
		return fmt.Errorf("reopen probes: %w", err)
	}
	// Compare every observation, including counts and the digest of all
	// observed points and ranges. Only the storage format has changed.
	if !reflect.DeepEqual(got, &expected) {
		return errors.New("probe observations differ from native handoff")
	}
	return ctx.Err()
}

type probeReceipt struct {
	Status     string `json:"status"`
	HandoffSHA string `json:"handoffSHA256"`
	ParentID   string `json:"parentID"`
	ChildID    string `json:"childID"`
}

func verifyProbes(ctx context.Context, dir, expected string) (*probeReceipt, error) {
	var r handoffReport
	if err := readPinned(filepath.Join(dir, "handoff.json"), expected, &r); err != nil {
		return nil, err
	}
	if r.Status != "HANDOFF_OK" || !r.Exported {
		return nil, errors.New("not a published handoff probe bundle")
	}
	if err := recheckProbes(ctx, dir, &r); err != nil {
		return nil, err
	}
	return &probeReceipt{Status: "PROBES_OK", HandoffSHA: expected, ParentID: r.Plan.Parent.ID, ChildID: r.Plan.Child.ID}, nil
}
