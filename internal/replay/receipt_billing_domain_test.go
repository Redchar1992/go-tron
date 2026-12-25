package replay

import (
	"fmt"
	"math"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func cloneBillingValue118(p *int64) *int64 {
	if p == nil {
		return nil
	}
	n := *p
	return &n
}

func cloneBillingFixture118(f *ContractBlockFixture) *ContractBlockFixture {
	g := *f
	g.blockInfos = slices.Clone(f.blockInfos)
	for i := range g.blockInfos {
		row := &g.blockInfos[i]
		if row.Resource != nil {
			r := *row.Resource
			r.EnergyUsageTotal = cloneBillingValue118(r.EnergyUsageTotal)
			r.EnergyPenaltyTotal = cloneBillingValue118(r.EnergyPenaltyTotal)
			row.Resource = &r
		}
		row.ContractResult = slices.Clone(row.ContractResult)
		row.Logs = slices.Clone(row.Logs)
		for j := range row.Logs {
			row.Logs[j].Topics = slices.Clone(row.Logs[j].Topics)
		}
	}
	return &g
}

type billingChange118 struct {
	position int
	field    string
	value    int64
}

func changeBilling118(t *testing.T, f *ContractBlockFixture, c billingChange118) {
	t.Helper()
	row := &f.blockInfos[c.position]
	r := row.Resource
	switch c.field {
	case "fee":
		row.Fee = c.value
	case "net_usage":
		r.NetUsage = c.value
	case "net_fee":
		r.NetFee = c.value
	case "energy_fee":
		r.EnergyFee = c.value
	case "energy_usage":
		r.EnergyUsage = c.value
	case "origin_energy_usage":
		r.OriginEnergyUsage = c.value
	case "energy_usage_total":
		r.EnergyUsageTotal = &c.value
	case "energy_penalty_total":
		r.EnergyPenaltyTotal = &c.value
	default:
		t.Fatal("test selected an unknown billing field")
	}
}

type billingSnapshot118 struct {
	vm    map[string]Receipt
	cov   *ReceiptCoverage
	bills []ArchivedBill
}

func checkOrderedBills118(t *testing.T, f *ContractBlockFixture) billingSnapshot118 {
	t.Helper()
	vm, cov, err := f.ResolvedReceipts()
	checkpointVM, checkpointCov, bills, checkpointErr := f.CheckpointOracles()
	if err != nil || checkpointErr != nil || cov == nil || checkpointCov == nil || len(vm) != 208 ||
		len(bills) != 556 || !reflect.DeepEqual(checkpointVM, vm) {
		t.Fatalf("original receipt/checkpoint inputs should agree: VM=%d, bills=%d, err=%v / %v", len(vm), len(bills), err, checkpointErr)
	}
	if cov.Transactions != 556 || cov.VMResults != 208 || len(cov.Outcomes) != 2 ||
		cov.Outcomes["SUCCESS"] != 201 || cov.Outcomes["OUT_OF_ENERGY"] != 7 ||
		checkpointCov.Transactions != cov.Transactions || checkpointCov.VMResults != cov.VMResults ||
		!reflect.DeepEqual(checkpointCov.Outcomes, cov.Outcomes) || cov.Storage != nil ||
		checkpointCov.Storage == nil || checkpointCov.Storage.SHA256 != f.CheckpointStorageSHA256 ||
		checkpointCov.Storage.WithWrites != 133 || checkpointCov.Storage.Empty != 1 ||
		checkpointCov.Storage.Unknown != 74 || checkpointCov.Storage.Words != 265 {
		t.Fatal("receipt coverage or pinned storage obligations changed")
	}
	for i, bill := range bills {
		row := f.blockInfos[i]
		r := row.Resource
		if bill.ID != f.Block.Transactions[i].TxID || bill.ID != row.ID || bill.Fee != row.Fee ||
			bill.NetUsage != r.NetUsage || bill.NetFee != r.NetFee || !reflect.DeepEqual(bill.EnergyTotal, r.EnergyUsageTotal) {
			t.Fatalf("archive bill order, values or presence changed at zero-based row %d", i)
		}
		got, ok := vm[row.ID]
		if r.Result == "" {
			if ok {
				t.Fatalf("native row %d cannot be a VM result", i)
			}
			continue
		}
		total := int64(0)
		if r.EnergyUsageTotal != nil {
			total = *r.EnergyUsageTotal
		}
		if !ok || got.Result != r.Result || got.Fee != row.Fee || got.NetUsage != r.NetUsage ||
			got.NetFee != r.NetFee || got.EnergyFee != r.EnergyFee || got.EnergyUsage != r.EnergyUsage ||
			got.OriginEnergyUsage != r.OriginEnergyUsage || got.EnergyUsageTotal != total ||
			!reflect.DeepEqual(got.EnergyPenaltyTotal, r.EnergyPenaltyTotal) {
			t.Fatalf("VM result/billing projection changed at zero-based row %d", i)
		}
	}
	return billingSnapshot118{vm, cov, bills}
}

func expectNegativeBill118(t *testing.T, f *ContractBlockFixture, c billingChange118) {
	t.Helper()
	vm, cov, a := f.ResolvedReceipts()
	checkpointVM, checkpointCov, bills, b := f.CheckpointOracles()
	want := fmt.Sprintf("replay: negative receipt %s at block %d transaction %d", c.field, f.Block.Number, c.position)
	t.Logf("position=%d field=%s value=%d ResolvedReceipts vm=%d coverage=%t err=%v", c.position, c.field, c.value, len(vm), cov != nil, a)
	t.Logf("position=%d field=%s value=%d CheckpointOracles vm=%d coverage=%t bills=%d err=%v",
		c.position, c.field, c.value, len(checkpointVM), checkpointCov != nil, len(bills), b)
	// On the unmodified implementation, expose what would have reached
	// the measured bills, without printing a transaction or account.
	if b == nil && len(bills) == 556 {
		if c.position == 0 && c.field == "fee" {
			t.Logf("unexpected native bill at row 0: fee=%d", bills[0].Fee)
		} else if c.position == 105 && c.field == "net_usage" {
			r, exists := vm[bills[105].ID]
			t.Logf("unexpected failed VM bill at row 105: net_usage=%d result=%s vm_present=%t vm_net_usage=%d total_absent=%t",
				bills[105].NetUsage, r.Result, exists, r.NetUsage, bills[105].EnergyTotal == nil)
		}
	}
	if vm != nil || cov != nil || a == nil || a.Error() != want {
		t.Errorf("ResolvedReceipts must report %q and return no map or coverage", want)
	}
	if checkpointVM != nil || checkpointCov != nil || bills != nil || b == nil || b.Error() != want {
		t.Errorf("CheckpointOracles must report %q and return no map, coverage, or bills", want)
	}
}

func TestReceiptBillingDomain118(t *testing.T) {
	path := filepath.Join("..", "..", "test", "differential", "testdata", "contract_block.json")
	f, err := LoadContractBlock(path)
	if err != nil {
		t.Fatal(err)
	}
	if f.Block.Number != 86495208 || len(f.blockInfos) != 556 ||
		f.ReceiptArchiveSHA256 != "ed9119f9a3be29ea55a61ef96629ad944c09a4258e67deb22f81aedae86758a6" {
		t.Fatal("need the original pinned 556-row receipt fixture")
	}
	if f.blockInfos[0].Resource.Result != "" || f.blockInfos[1].Resource.Result != "SUCCESS" ||
		f.blockInfos[105].Resource.Result != "OUT_OF_ENERGY" || f.blockInfos[105].Resource.EnergyUsageTotal != nil ||
		f.blockInfos[105].Resource.EnergyPenaltyTotal != nil || f.blockInfos[555].Resource.Result != "SUCCESS" {
		t.Fatal("fixture is missing the native, successful VM, or omitted failed VM operands")
	}
	before := cloneBillingFixture118(f)
	baseline := checkOrderedBills118(t, f)
	restore := func(t *testing.T) {
		t.Helper()
		if !reflect.DeepEqual(f.blockInfos, before.blockInfos) {
			t.Error("original receipt rows were mutated")
		}
		if got := checkOrderedBills118(t, f); !reflect.DeepEqual(got, baseline) {
			t.Error("original receipt and checkpoint billing results did not restore")
		}
		t.Log("untouched original restored: ordered bills=556 VM outcomes=208")
	}
	for _, c := range []struct {
		name   string
		change billingChange118
	}{
		{"native-0-fee", billingChange118{0, "fee", -1}},
		{"failed-vm-105-net-usage", billingChange118{105, "net_usage", -1}},
		{"success-vm-tail-net-fee", billingChange118{555, "net_fee", -1}},
		{"success-vm-energy-fee", billingChange118{1, "energy_fee", -1}},
		{"success-vm-energy-usage", billingChange118{1, "energy_usage", -1}},
		{"success-vm-origin-energy-usage", billingChange118{1, "origin_energy_usage", -1}},
		{"success-vm-total-min-int64", billingChange118{1, "energy_usage_total", math.MinInt64}},
		{"success-vm-penalty", billingChange118{555, "energy_penalty_total", -1}},
	} {
		t.Run(c.name, func(t *testing.T) {
			defer restore(t)
			g := cloneBillingFixture118(f)
			changeBilling118(t, g, c.change)
			expectNegativeBill118(t, g, c.change)
		})
	}
	t.Run("first-of-two-bad-positions", func(t *testing.T) {
		defer restore(t)
		g := cloneBillingFixture118(f)
		changeBilling118(t, g, billingChange118{555, "net_fee", -1})
		first := billingChange118{105, "net_usage", -1}
		changeBilling118(t, g, first)
		expectNegativeBill118(t, g, first)
	})
	t.Run("original-presence-and-explicit-zero", func(t *testing.T) {
		defer restore(t)
		var missing []int
		for i, b := range baseline.bills {
			r, ok := baseline.vm[b.ID]
			if ok && b.EnergyTotal == nil {
				if r.Result != "OUT_OF_ENERGY" || r.EnergyPenaltyTotal != nil {
					t.Fatalf("wrong absent-total receipt at row %d", i)
				}
				missing = append(missing, i)
			}
		}
		if !slices.Equal(missing, []int{105, 125, 170, 299, 352, 447, 530}) {
			t.Fatalf("wrong absent VM total positions: %v", missing)
		}
		g := cloneBillingFixture118(f)
		changeBilling118(t, g, billingChange118{105, "energy_usage_total", 0})
		zero := checkOrderedBills118(t, g)
		if total := zero.bills[105].EnergyTotal; total == nil || *total != 0 || zero.vm[zero.bills[105].ID].EnergyPenaltyTotal != nil {
			t.Fatal("explicit zero total or omitted penalty were lost")
		}
		changeBilling118(t, g, billingChange118{105, "energy_penalty_total", 0})
		zero = checkOrderedBills118(t, g)
		if penalty := zero.vm[zero.bills[105].ID].EnergyPenaltyTotal; penalty == nil || *penalty != 0 {
			t.Fatal("explicit zero penalty was lost")
		}
		t.Logf("absent VM totals=%v; explicit zero total and penalty at row 105 stay measurements", missing)
	})
	for _, c := range []struct {
		name   string
		change billingChange118
		want   string
	}{
		{"penalty-still-needs-total", billingChange118{105, "energy_penalty_total", 0}, "penalty without receipt total"},
		{"penalty-still-bounded-by-total", billingChange118{1, "energy_penalty_total", math.MaxInt64}, "invalid energy penalty"},
	} {
		t.Run(c.name, func(t *testing.T) {
			defer restore(t)
			g := cloneBillingFixture118(f)
			changeBilling118(t, g, c.change)
			vm, cov, a := g.ResolvedReceipts()
			vm2, cov2, bills, b := g.CheckpointOracles()
			if vm != nil || cov != nil || a == nil || !strings.Contains(a.Error(), c.want) ||
				vm2 != nil || cov2 != nil || bills != nil || b == nil || !strings.Contains(b.Error(), c.want) {
				t.Fatalf("original rule %q did not reject both entries without partial results", c.want)
			}
			t.Logf("unchanged rule at row %d: %s", c.change.position, c.want)
		})
	}
}
