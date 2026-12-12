package node

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/bandwidth"
	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/checkpoint"
	"github.com/Redchar1992/go-tron/internal/db"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/replay"
	"github.com/Redchar1992/go-tron/internal/state"
)

// CheckpointReport deliberately separates execution, receipt comparisons and post-state.
// Child comparison covers the actual read/write set and the required fee stocks,
// not all untouched chain state.
type CheckpointReport struct {
	EnergyActivity           *replay.EnergyActivityAudit `json:"energyActivity,omitempty"`
	EnergyParent             *ParentEnergyComparison     `json:"energyParent,omitempty"`
	Settlement               *CheckpointSettlement       `json:"settlement,omitempty"`
	ParentRotationRowMatched bool                        `json:"parentRotationRowMatched,omitempty"`
	TransactionIndex         *TransactionIndexReport     `json:"transactionIndex,omitempty"`
	NativeFeeCounters        []NativeFeeComparison       `json:"nativeFeeCounters,omitempty"` // only with independent child input
	NativeHeaderAdmission    bool                        `json:"nativeHeaderAdmission"`       // effective parent key, signed references and new recent row
	RecallClocksChecked      int                         `json:"recallClocksChecked,omitempty"`
	RecallClocksMatched      int                         `json:"recallClocksMatched,omitempty"`
	replay.ContractBlockReport
	ParentReadSet        string   `json:"parentReadSet,omitempty"`
	ReadSetScope         string   `json:"readSetScope,omitempty"`
	ChildReadSet         string   `json:"childReadSet,omitempty"`
	ParentID             string   `json:"parentID"`
	AcceptedTransactions int      `json:"acceptedTransactions"`
	BillsChecked         int      `json:"billsChecked"`
	BillsMatched         int      `json:"billsMatched"`
	ParentReadKeys       int      `json:"parentReadKeys"`
	ChildKeysChecked     int      `json:"childKeysChecked"`
	ChildKeysMatched     int      `json:"childKeysMatched"`
	NotVerified          []string `json:"notVerified"`
}

type NativeFeeComparison struct {
	Property       string `json:"property"`
	ParentSun      int64  `json:"parentSun"`
	GoChildSun     int64  `json:"goChildSun"`
	NativeChildSun int64  `json:"nativeChildSun"`
}

// The immutable base is only ever read. Committing a successful block here
// collects its writes in RAM so they can be compared to a separate child checkpoint.
type checkpointOverlay struct {
	scannedWitnesses bool
	*checkpoint.Snapshot
	read   map[string]bool
	writes map[string]db.Mutation
}

func (o *checkpointOverlay) Scan(prefix []byte) ([]db.KVPair, error) {
	rows, err := o.Snapshot.Scan(prefix)
	if err != nil {
		return nil, err
	}
	if string(prefix) == "w/" {
		o.scannedWitnesses = true
	}
	for _, row := range rows {
		o.read[string(row.Key)] = true
	}
	return rows, nil
}
func (o *checkpointOverlay) Get(key []byte) ([]byte, error) {
	o.read[string(key)] = true
	return o.Snapshot.Get(key)
}
func (o *checkpointOverlay) Has(key []byte) (bool, error) {
	_, e := o.Get(key)
	if errors.Is(e, db.ErrNotFound) {
		return false, nil
	}
	return e == nil, e
}
func (o *checkpointOverlay) Apply(w []db.Mutation) error {
	for _, m := range w {
		o.writes[string(m.Key)] = m
	}
	return nil
}

func capsuleEqual(k, a, b []byte) bool {
	if bytes.Equal(a, b) {
		return true
	}
	group, _, _ := bytes.Cut(k, []byte("/"))
	var x, y proto.Message
	switch string(group) {
	case "a":
		x, y = &core.Account{}, &core.Account{}
	case "m":
		x, y = &core.SmartContract{}, &core.SmartContract{}
	case "ce":
		x, y = &core.ContractState{}, &core.ContractState{}
	case "ai", "ai2":
		x, y = &core.AssetIssueContract{}, &core.AssetIssueContract{}
	case "w":
		x, y = &core.Witness{}, &core.Witness{}
	case "dr":
		x, y = &core.DelegatedResource{}, &core.DelegatedResource{}
	case "di":
		x, y = &core.DelegatedResourceAccountIndex{}, &core.DelegatedResourceAccountIndex{}
	default:
		return false
	}
	return proto.Unmarshal(a, x) == nil && proto.Unmarshal(b, y) == nil && proto.Equal(x, y)
}
func evidenceHash(v []byte, exists bool) string {
	if !exists {
		return "absent"
	}
	return fmt.Sprintf("sha256:%x", sha256.Sum256(v))
}

// Summarize only actual writes committed to the revocable overlay. Mandatory
// keys follow the signed block, never the set the Go implementation happened to touch.
type TransactionIndexReport struct {
	Posted           int    `json:"posted"`
	RecentSlot       string `json:"recentSlot"`
	RecentSHA256     string `json:"recentSHA256"`
	ChildRowsChecked int    `json:"childRowsChecked"`
	ChildRowsMatched int    `json:"childRowsMatched"`
}

func requireIndexWrites(o *checkpointOverlay, b *core.Block) (*TransactionIndexReport, map[string]bool, error) {
	n := block.Number(b)
	ids := make([][]byte, 0, len(b.Transactions))
	required := map[string]bool{}
	check := func(k, v []byte) error {
		m, ok := o.writes[string(k)]
		if !ok || m.Delete || !bytes.Equal(m.Value, v) || required[string(k)] {
			return fmt.Errorf("missing, duplicate or wrong transaction-index write %x", k)
		}
		required[string(k)] = true
		return nil
	}
	height := binary.BigEndian.AppendUint64(nil, uint64(n))
	for _, tx := range b.Transactions {
		id := actuator.TxID(tx)
		k, e := state.TransactionIndexKey(id)
		if e != nil {
			return nil, nil, e
		}
		if e = check(k, height); e != nil {
			return nil, nil, e
		}
		ids = append(ids, id)
	}
	slot, v, e := state.RecentTransactionRow(n, ids)
	if e != nil {
		return nil, nil, e
	}
	if e = check(state.RecentTransactionKey(slot), v); e != nil {
		return nil, nil, e
	}
	return &TransactionIndexReport{Posted: len(ids), RecentSlot: hex.EncodeToString(slot), RecentSHA256: fmt.Sprintf("%x", sha256.Sum256(v))}, required, nil
}
func compareChild(report *CheckpointReport, parent *checkpointOverlay, child *checkpoint.Snapshot, indexKeys map[string]bool, feeProperties ...string) error {
	keys := map[string]bool{}
	feeKeys := map[string]string{}
	if parent.scannedWitnesses {
		// Compare both complete ranges, including an unexpected child-only candidate.
		rows, e := child.Scan([]byte("w/"))
		if e != nil {
			return e
		}
		for _, row := range rows {
			keys[string(row.Key)] = true
		}
	}
	for _, name := range feeProperties {
		key := "p/" + name
		keys[key] = true // compare even if the executor accidentally skips both its read and write
		feeKeys[key] = name
	}
	for k := range parent.read {
		keys[k] = true
	}
	for k := range parent.writes {
		keys[k] = true
	}
	order := make([]string, 0, len(keys))
	for k := range keys {
		order = append(order, k)
	}
	sort.Strings(order)
	for _, key := range order {
		k := []byte(key)
		m, written := parent.writes[key]
		got, present := m.Value, !m.Delete
		if !written {
			v, e := parent.Snapshot.Get(k)
			if e != nil && !errors.Is(e, db.ErrNotFound) {
				return e
			}
			got, present = v, e == nil
		}
		want, e := child.Get(k)
		if e != nil && !errors.Is(e, db.ErrNotFound) {
			return e
		}
		exists := e == nil
		if name, required := feeKeys[key]; required {
			base, err := parent.Snapshot.Get(k)
			if err != nil {
				return err
			}
			if !present || !exists || len(base) != 8 || len(got) != 8 || len(want) != 8 {
				return fmt.Errorf("incomplete native fee counter %s", name)
			}
			report.NativeFeeCounters = append(report.NativeFeeCounters, NativeFeeComparison{
				Property: name, ParentSun: int64(binary.BigEndian.Uint64(base)), GoChildSun: int64(binary.BigEndian.Uint64(got)), NativeChildSun: int64(binary.BigEndian.Uint64(want)),
			})
		}
		if indexKeys[key] {
			report.TransactionIndex.ChildRowsChecked++
			if present && exists && bytes.Equal(got, want) {
				report.TransactionIndex.ChildRowsMatched++
			}
		}
		report.ChildKeysChecked++
		if present == exists && (!present || capsuleEqual(k, got, want)) {
			report.ChildKeysMatched++
		} else {
			addDivergence(&report.ContractBlockReport, "block", "postState:"+hex.EncodeToString(k), evidenceHash(got, present), evidenceHash(want, exists))
		}
	}
	return child.Verify()
}

func CheckpointReplayFile(path, parentPath, childPath string) (*CheckpointReport, error) {
	return CheckpointReplayExport(path, parentPath, childPath, "")
}
func CheckpointReplayExport(path, parentPath, childPath, exportDir string) (*CheckpointReport, error) {
	f, e := replay.LoadContractBlock(path)
	if e != nil {
		return nil, e
	}
	b, e := f.SignedBlock()
	if e != nil {
		return nil, e
	}
	if e = f.Block.Check(b); e != nil {
		return nil, e
	}
	r := &CheckpointReport{
		ContractBlockReport: replay.ContractBlockReport{
			BlockID: f.Block.BlockID, BlockNumber: f.Block.Number,
			BlockTransactions: len(b.Transactions), RootMatched: true,
		},
		NotVerified: []string{"DPoS election history and state changes outside the observed Go read/write set"},
	}
	defer func() {
		if r.Settlement == nil {
			r.NotVerified = append(r.NotVerified, "parent transaction permissions")
		}
	}()
	if f.ParentHeader == nil || f.ParentHeader.Number != f.Block.Number-1 {
		return r, errors.New("checkpoint replay requires the immediate parent")
	}
	h, e := f.ParentHeader.CapturedHeader()
	if e != nil {
		return r, e
	}
	root := &core.Block{BlockHeader: h}
	id, e := block.ID(root)
	if e != nil || hex.EncodeToString(id) != f.ParentHeader.BlockID || !bytes.Equal(id, block.ParentHash(b)) {
		return r, errors.New("checkpoint parent does not link to signed target")
	}
	r.ParentID = f.ParentHeader.BlockID
	r.HeaderAdmission, e = f.AuditHeaderAdmission(b)
	if e != nil {
		return r, e
	}
	vm, cov, bills, e := f.CheckpointOracles()
	if e != nil {
		return r, e
	}
	r.ReceiptOracle = cov
	var policy replay.WirePolicy
	r.BandwidthAudit, policy, _, e = f.AuditBandwidth(b)
	if e != nil {
		return r, e
	}
	r.DelegationAudit, e = f.AuditDelegations(b)
	if e != nil {
		return r, e
	}
	r.EnergyActivity, e = f.AuditEnergyActivity(path)
	if e != nil {
		return r, e
	}
	if e = checkpoint.ValidateExport(exportDir, parentPath, childPath); e != nil {
		return r, e
	}
	p, e := checkpoint.Open(parentPath, checkpoint.Anchor{Number: f.ParentHeader.Number, ID: r.ParentID, Timestamp: f.ParentHeader.Timestamp})
	if e != nil {
		return r, e
	}
	defer p.Close()
	r.PreStateAnchorMatched = true
	var child *checkpoint.Snapshot
	if childPath != "" {
		child, e = checkpoint.Open(childPath, checkpoint.Anchor{Number: f.Block.Number, ID: f.Block.BlockID, Timestamp: f.Block.Timestamp})
		if e != nil {
			return r, e
		}
		defer child.Close()
		if !child.MatchesTipSignature(b.GetBlockHeader().GetWitnessSignature()) {
			return r, errors.New("native child witness signature differs from signed target")
		}
	} else {
		r.NotVerified = append(r.NotVerified, "no independent post-block snapshot")
	}
	overlay := &checkpointOverlay{Snapshot: p, read: map[string]bool{}, writes: map[string]db.Mutation{}}
	if a := r.HeaderAdmission; a != nil && a.Rotation != nil {
		row, err := overlay.Get([]byte(activeScheduleKey))
		if err != nil {
			return r, fmt.Errorf("independent parent active_witnesses: %w", err)
		}
		if hex.EncodeToString(row) != a.Rotation.RawHex {
			return r, errors.New("native parent active_witnesses disagrees with held-out historical rotation")
		}
		r.ParentRotationRowMatched = true
	}
	m := NewManager(db.NewDatabase(overlay), 0)
	m.checkpointAdmission = true
	// Start() seeds a genesis maintenance time. A checkpoint already contains
	// the real parent clock, schedule and stakes; initialize only the fork head.
	if e = m.khaos.Start(root); e != nil {
		return r, e
	}
	var execs []*actuator.Receipt
	var fees []bandwidth.Receipt
	m.SetReceiptSink(func(_ int64, rs []*actuator.Receipt) { execs = rs })
	m.SetFeeReceiptSink(func(_ int64, rs []bandwidth.Receipt) { fees = rs })
	// No leniency, synthetic funding, state provider, ID filter or target-derived input.
	var settlement *CheckpointSettlement
	m.settlementSink = func(s *CheckpointSettlement) { settlement = s }
	e = m.PushBlock(b)
	r.ParentReadKeys = len(overlay.read)
	if err := p.Fault(); err != nil {
		return r, err
	}
	if e != nil {
		// Keep the exact reads leading to a reproducible execution rejection. A
		// prefix export is NOT a complete parent state or an applied block.
		if exportDir != "" {
			path, exportErr := p.Export(exportDir)
			if exportErr != nil {
				return r, errors.Join(e, exportErr)
			}
			r.ParentReadSet = path
			r.ReadSetScope = "verified input prefix of a rejected block"
		}
		return r, fmt.Errorf("checkpoint block did not apply: %w", e)
	}
	if settlement == nil {
		return r, errors.New("missing checkpoint block settlement")
	}
	if settlement.Permissions == nil || settlement.Permissions.Transactions != len(b.Transactions) {
		return r, errors.New("incomplete parent transaction permission checks")
	}
	r.Settlement = settlement
	if r.BandwidthAudit != nil && !settlement.matches(policy) {
		return r, errors.New("native reward policy disagrees with approved parent proposals")
	}
	if a := r.HeaderAdmission; a != nil && a.Rotation != nil && a.Rotation.ParentProduction != nil {
		base := state.New(db.NewDatabase(overlay))
		if err := verifyProductionWindow(base, a.Rotation.ParentProduction); err != nil {
			return r, fmt.Errorf("parent production: %w", err)
		}
		if err := verifyProductionWindow(m.state, a.Rotation.ChildProduction); err != nil {
			return r, fmt.Errorf("child production: %w", err)
		}
		settlement.ProductionWindowsMatched = true
	}
	if a := r.HeaderAdmission; a != nil && a.HashHistory != nil {
		base := state.New(db.NewDatabase(overlay))
		if err := verifyHistoryWindow(base, m.state, settlement.HashHistory, a.HashHistory); err != nil {
			return r, err
		}
		r.ParentReadKeys = len(overlay.read)
	}
	if r.EnergyActivity != nil {
		if e = compareEnergyParent(r, state.New(db.NewDatabase(overlay))); e != nil {
			return r, e
		}
		if e = p.Fault(); e != nil {
			return r, e
		}
		r.ParentReadKeys = len(overlay.read)
	}
	r.ParentLinked = true
	r.NativeHeaderAdmission = true
	r.AcceptedTransactions = len(b.Transactions)
	if len(fees) != len(bills) || len(execs) != cov.VMResults {
		return r, fmt.Errorf("incomplete execution: got %d fee, %d VM receipts; want %d/%d", len(fees), len(execs), len(bills), cov.VMResults)
	}
	vi := 0
	for i, w := range bills {
		fee := fees[i]
		if hex.EncodeToString(fee.TxID) != w.ID {
			return r, fmt.Errorf("out-of-order fee receipt at %d", i)
		}
		energyBurn := int64(0)
		if want, ok := vm[w.ID]; ok {
			if vi >= len(execs) || execs[vi] == nil || hex.EncodeToString(execs[vi].TxID) != w.ID {
				return r, fmt.Errorf("out-of-order VM receipt at %d", i)
			}
			got := execs[vi]
			vi++
			energyBurn = got.Energy.EnergyFee
			n := len(r.Divergences)
			r.ContractTxs++
			r.Checked++
			scope := replay.ContractBlockScope{CompareReturn: true, CompareLogs: true, CompareStorage: want.StorageWrites != nil, CompareEnergy: w.EnergyTotal != nil}
			if e = compareReceipt(&r.ContractBlockReport, w.ID, got, want, scope); e != nil {
				return r, e
			}
			if want.EnergyPenaltyTotal == nil {
				markUnverified(&r.ContractBlockReport, w.ID, "energyPenaltyTotal")
			}
			if w.EnergyTotal == nil {
				for _, v := range []struct {
					field     string
					got, want int64
				}{{"energyFee", got.Energy.EnergyFee, want.EnergyFee}, {"originEnergyUsage", got.Energy.OriginEnergyUsage, want.OriginEnergyUsage}, {"energyUsage", got.Energy.EnergyUsage, want.EnergyUsage}} {
					if v.got != v.want {
						addDivergence(&r.ContractBlockReport, w.ID, v.field, fmt.Sprint(v.got), fmt.Sprint(v.want))
					}
				}
			}
			if n == len(r.Divergences) {
				r.Matched++
			}
		}
		n := len(r.Divergences)
		r.BillsChecked++
		for _, v := range []struct {
			field     string
			got, want int64
		}{{"netUsage", fee.NetUsage + fee.FreeNetUsage, w.NetUsage}, {"netFee", fee.NetFee, w.NetFee}, {"totalFee", fee.Fee + energyBurn, w.Fee}} {
			if v.got != v.want {
				addDivergence(&r.ContractBlockReport, w.ID, v.field, fmt.Sprint(v.got), fmt.Sprint(v.want))
			}
		}
		if len(r.Divergences) == n {
			r.BillsMatched++
		}
	}
	if e = compareRecallClocks(r, m.state); e != nil {
		return r, e
	}
	if e = m.db.CommitAllAtomic(nil); e != nil {
		return r, e
	}
	var indexKeys map[string]bool
	r.TransactionIndex, indexKeys, e = requireIndexWrites(overlay, b)
	if e != nil {
		return r, e
	}
	if child != nil {
		if e = compareChild(r, overlay, child, indexKeys, burnStock, ordinaryNetStock, createNetStock); e != nil {
			return r, e
		}
	}
	if e = p.Verify(); e != nil {
		return r, e
	}
	if exportDir != "" {
		r.ReadSetScope = "Go-observed path of the applied block"
		r.ParentReadSet, e = p.Export(exportDir)
		if e != nil {
			return r, e
		}
		if child != nil {
			r.ChildReadSet, e = child.Export(exportDir)
			if e != nil {
				return r, e
			}
		}
	}
	if len(r.Divergences) > 0 {
		return r, fmt.Errorf("checkpoint replay: %d divergence(s)", len(r.Divergences))
	}
	return r, nil
}
