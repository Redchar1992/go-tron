package api

import (
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/address"
	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/config"
	"github.com/Redchar1992/go-tron/internal/db"
	apiProto "github.com/Redchar1992/go-tron/internal/proto/api"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"github.com/Redchar1992/go-tron/internal/state"
	"google.golang.org/protobuf/proto"
)

type walletResourceBackend struct {
	mockBackend
	view WalletResourceHead
	st   *state.State
}

func (b *walletResourceBackend) LocalAccountResourceAtHead(addr []byte) (*apiProto.AccountResourceMessage, WalletResourceHead, error) {
	a, err := b.st.Accounts.Get(addr)
	if err == db.ErrNotFound {
		return nil, b.view, nil
	}
	if err != nil {
		return nil, b.view, err
	}
	result, err := actuator.AccountResource(b.st, a)
	return result, b.view, err
}

func (b *walletResourceBackend) LocalChainParametersAtHead() (*core.ChainParameters, WalletResourceHead, error) {
	result, err := b.st.Properties.ChainParameters()
	return result, b.view, err
}

func resourceServer(t *testing.T) (http.Handler, *walletResourceBackend) {
	t.Helper()
	cfg, err := config.Load("../../configs/mainnet-sync.example.json")
	if err != nil {
		t.Fatal(err)
	}
	genesis, err := hex.DecodeString(config.MainnetGenesisID)
	if err != nil {
		t.Fatal(err)
	}
	head := &core.BlockHeaderRaw{Number: 1, ParentHash: genesis, Timestamp: 30_100 * 3000}
	id, err := block.ID(&core.Block{BlockHeader: &core.BlockHeader{RawData: head}})
	if err != nil {
		t.Fatal(err)
	}
	b := &walletResourceBackend{st: state.New(db.NewDatabase(db.NewMemKV())), view: WalletResourceHead{
		Header: head, ID: [block.HashLen]byte(id), GenesisID: [block.HashLen]byte(genesis),
	}}
	if err := b.st.Properties.SaveResourceGenesisTimestamp(100 * 3000); err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]int64{
		"LATEST_BLOCK_HEADER_TIMESTAMP": head.Timestamp, "ALLOW_SAME_TOKEN_NAME": 1, "FREE_NET_LIMIT": 600,
		"TOTAL_NET_LIMIT": 1000, "TOTAL_NET_WEIGHT": 10, "TOTAL_TRON_POWER_WEIGHT": 35,
		"TOTAL_ENERGY_LIMIT": 12_000, "TOTAL_ENERGY_CURRENT_LIMIT": 10_000, "TOTAL_ENERGY_WEIGHT": 20,
		"UNFREEZE_DELAY_DAYS": 14, "ALLOW_CANCEL_ALL_UNFREEZE_V2": 1, "ALLOW_HARDEN_RESOURCE_CALCULATION": 1,
		"ALLOW_TVM_SHANGHAI": 1, "ALLOW_BLACKHOLE_OPTIMIZATION": 1, "ADAPTIVE_RESOURCE_LIMIT_TARGET_RATIO": 2880,
		"TRANSACTION_FEE": 1000, "ENERGY_FEE": 420, "ALLOW_TVM_RESOURCE_OPTIMIZATION": 1,
	} {
		if err := b.st.Properties.PutInt64([]byte(k), v); err != nil {
			t.Fatal(err)
		}
	}
	s := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	s.SetBackend(b)
	return s.httpHandler(), b
}

func resourceHTTP(t *testing.T, handler http.Handler, method, url, body string, want int) []byte {
	t.Helper()
	req := httptest.NewRequest(method, url, strings.NewReader(body))
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != want {
		t.Fatalf("%s %s returned %d, want %d: %s", method, url, rec.Code, want, rec.Body)
	}
	return rec.Body.Bytes()
}

const resourceAddr = "41ab827b005a9cf03836400cc29272ebae40c80002"
const resourceURL = "/wallet/getaccountresource"

func TestWalletAccountResourceAtHead(t *testing.T) {
	h, b := resourceServer(t)
	raw, err := hex.DecodeString(resourceAddr)
	if err != nil {
		t.Fatal(err)
	}
	addr, err := address.FromBytes(raw)
	if err != nil {
		t.Fatal(err)
	}
	a := &core.Account{Address: raw,
		FreeNetUsage: 100, LatestConsumeFreeTime: 15_600,
		NetUsage: 60, LatestConsumeTime: 29_995, NetWindowSize: 10_999, NetWindowOptimized: true,
		Frozen: []*core.Account_Frozen{{FrozenBalance: 1_000_000}},
		FrozenV2: []*core.Account_FreezeV2{
			{Type: core.ResourceCode_ENERGY, Amount: 2_500_000},
			{Type: core.ResourceCode_BANDWIDTH, Amount: 500_000},
		},
		AcquiredDelegatedFrozenV2BalanceForBandwidth: 1_000_000,
		DelegatedFrozenV2BalanceForBandwidth:         2_000_000,
		AccountResource: &core.Account_AccountResource{
			EnergyUsage: 1200, LatestConsumeTimeForEnergy: 29_900, EnergyWindowSize: 200_123, EnergyWindowOptimized: true,
			AcquiredDelegatedFrozenBalanceForEnergy: 500_000, StorageLimit: 99, StorageUsage: 11,
		},
		Votes:                      []*core.Vote{{VoteCount: 2}, {VoteCount: 3}},
		AssetV2:                    map[string]int64{"1000001": 99},
		FreeAssetNetUsageV2:        map[string]int64{"1000001": 20, "1000002": 8},
		LatestAssetOperationTimeV2: map[string]int64{"1000001": 15_600, "1000002": 15_600},
	}
	if err := b.st.Accounts.Put(a); err != nil {
		t.Fatal(err)
	}
	for id, limit := range map[string]int64{"1000001": 100, "1000002": 200} {
		if err := b.st.AssetIssues.Put(&core.AssetIssueContract{Id: id, Name: []byte("asset"), OwnerAddress: raw, FreeAssetNetLimit: limit}, true); err != nil {
			t.Fatal(err)
		}
	}
	const expected = `{"freeNetUsed":50,"freeNetLimit":600,"NetUsed":30,"NetLimit":250,
	"EnergyUsed":600,"EnergyLimit":1500,"TotalNetLimit":1000,"TotalNetWeight":10,
	"TotalEnergyLimit":10000,"TotalEnergyWeight":20,"TotalTronPowerWeight":35,
	"tronPowerLimit":6,"tronPowerUsed":5,"storageLimit":99,"storageUsed":11,
	"assetNetUsed":[{"key":"1000001","value":10},{"key":"1000002","value":4}],
	"assetNetLimit":[{"key":"1000001","value":100},{"key":"1000002","value":200}]}`
	var want map[string]any
	if err := json.Unmarshal([]byte(expected), &want); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ method, query, body string }{
		{"POST", "", `{"address":"` + resourceAddr + `","visible":false}`},
		{"POST", "", `{"address":"` + addr.Base58() + `","visible":true}`},
		{"POST", "?int64_as_string=true", `{"address":"` + resourceAddr + `"}`},
		{"GET", "?address=" + resourceAddr, ""},
		{"GET", "?address=" + resourceAddr + "&int64_as_string=false", ""},
		{"GET", "?visible=true&address=" + addr.Base58(), ""},
	} {
		data := resourceHTTP(t, h, c.method, resourceURL+c.query, c.body, 200)
		var got map[string]any
		if err := json.Unmarshal(data, &got); err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("%s %s: got %s, %v", c.method, c.query, data, err)
		}
	}
	t.Run("int64_as_string", func(t *testing.T) {
		data := resourceHTTP(t, h, "GET", resourceURL+"?address="+resourceAddr+"&int64_as_string=true", "", 200)
		const expectedStrings = `{"freeNetUsed":"50","freeNetLimit":"600","NetUsed":"30","NetLimit":"250",
		"EnergyUsed":"600","EnergyLimit":"1500","TotalNetLimit":"1000","TotalNetWeight":"10",
		"TotalEnergyLimit":"10000","TotalEnergyWeight":"20","TotalTronPowerWeight":"35",
		"tronPowerLimit":"6","tronPowerUsed":"5","storageLimit":"99","storageUsed":"11",
		"assetNetUsed":[{"key":"1000001","value":"10"},{"key":"1000002","value":"4"}],
		"assetNetLimit":[{"key":"1000001","value":"100"},{"key":"1000002","value":"200"}]}`
		var got, want map[string]any
		if err := json.Unmarshal([]byte(expectedStrings), &want); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, &got); err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("string resources = %s, %v", data, err)
		}
	})
	if stored, err := b.st.Accounts.Get(raw); err != nil || !proto.Equal(stored, a) {
		t.Fatalf("resource query changed stored account: %v, %v", stored, err)
	}
	b.view.ID[31] ^= 1
	resourceHTTP(t, h, "GET", resourceURL+"?address="+resourceAddr, "", 502)
}

func TestWalletAccountResourceForm(t *testing.T) {
	h, b := resourceServer(t)
	raw, err := hex.DecodeString(resourceAddr)
	if err != nil {
		t.Fatal(err)
	}
	addr, err := address.FromBytes(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.st.Accounts.Put(&core.Account{Address: raw}); err != nil {
		t.Fatal(err)
	}
	const form = "address=" + resourceAddr
	for _, tc := range []struct {
		name, path, body string
		status           int
	}{
		{"hex", resourceURL, form, 200},
		{"encoded", resourceURL + "?int64_as_string=true", "address=%34" + resourceAddr[1:] + "&visible=false", 200},
		{"base58", resourceURL, "visible=true&address=" + addr.Base58(), 200},
		{"wrong visibility", resourceURL, form + "&visible=true", 400},
		{"missing visibility", resourceURL, "address=" + addr.Base58(), 400},
		{"invalid visibility", resourceURL, form + "&visible=1", 400},
		{"duplicate address", resourceURL, form + "&" + form, 400},
		{"duplicate visibility", resourceURL, form + "&visible=false&visible=true", 400},
		{"unknown field", resourceURL, form + "&other=1", 400},
		{"bad escape", resourceURL, form + "&visible=%ZZ", 400},
		{"query conflict", resourceURL + "?visible=false", form, 400},
		{"too large", resourceURL, form + strings.Repeat("x", 4<<20), 413},
		{"getaccount unchanged", "/wallet/getaccount", form, 415},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("POST", tc.path, io.NopCloser(strings.NewReader(tc.body)))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tc.status {
				t.Fatalf("got %d, want %d: %s", rec.Code, tc.status, rec.Body)
			}
			if tc.status == 200 {
				var got struct{ FreeNetLimit int64 }
				if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.FreeNetLimit != 600 {
					t.Fatalf("resource response = %s, %v", rec.Body, err)
				}
			}
		})
	}
}

func TestWalletAccountResourceTargets(t *testing.T) {
	h, _ := resourceServer(t)
	for _, body := range []string{`{}`, `{"address":""}`, `{"address":"bad"}`,
		`{"address":"` + resourceAddr + `","visible":true}`, `{"address":"T9yD14Nj9j7xAB4dbGeiX9h8unkKHxuWwb"}`,
		`{"address":"` + resourceAddr + `","address":"` + resourceAddr + `"}`} {
		resourceHTTP(t, h, "POST", resourceURL, body, 400)
	}
	resourceHTTP(t, h, "GET", resourceURL, "", 400)
	resourceHTTP(t, h, "DELETE", resourceURL, "", 405)
	if got := resourceHTTP(t, h, "GET", resourceURL+"?address="+resourceAddr, "", 200); strings.TrimSpace(string(got)) != "{}" {
		t.Fatalf("unactivated account: %s", got)
	}
}

func TestWalletAccountResourceHardenSwitch(t *testing.T) {
	h, b := resourceServer(t)
	addr, err := hex.DecodeString(resourceAddr)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.st.Accounts.Put(&core.Account{Address: addr, FrozenV2: []*core.Account_FreezeV2{
		{Type: core.ResourceCode_ENERGY, Amount: 7_000_000},
		{Type: core.ResourceCode_BANDWIDTH, Amount: 7_000_000},
	}}); err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]int64{
		"TOTAL_ENERGY_CURRENT_LIMIT": 61, "TOTAL_ENERGY_WEIGHT": 7,
		"TOTAL_NET_LIMIT": 61, "TOTAL_NET_WEIGHT": 7,
	} {
		if err := b.st.Properties.PutInt64([]byte(k), v); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct{ gate, want int64 }{{0, 60}, {1, 61}} {
		if err := b.st.Properties.PutInt64([]byte("ALLOW_HARDEN_RESOURCE_CALCULATION"), tc.gate); err != nil {
			t.Fatal(err)
		}
		data := resourceHTTP(t, h, "GET", resourceURL+"?address="+resourceAddr, "", 200)
		var got struct{ EnergyLimit, NetLimit int64 }
		if err := json.Unmarshal(data, &got); err != nil || got.EnergyLimit != tc.want || got.NetLimit != tc.want {
			t.Fatalf("gate=%d: quotas = %s, %v", tc.gate, data, err)
		}
	}
}

func TestWalletChainParametersInt64AsString(t *testing.T) {
	h, b := resourceServer(t)
	if err := b.st.Properties.PutInt64([]byte("TOTAL_ENERGY_LIMIT"), 9_007_199_254_740_993); err != nil {
		t.Fatal(err)
	}
	const path = "/wallet/getchainparameters?int64_as_string=true"
	for _, tc := range []struct{ method, want string }{
		{"GET", `"9007199254740993"`},
		{"POST", `9007199254740993`},
	} {
		data := resourceHTTP(t, h, tc.method, path, "", 200)
		var got struct {
			Params []struct {
				Key   string
				Value json.RawMessage
			} `json:"chainParameter"`
		}
		if err := json.Unmarshal(data, &got); err != nil {
			t.Fatal(err)
		}
		values := map[string]string{}
		for _, param := range got.Params {
			values[param.Key] = string(param.Value)
		}
		if v := values["getTotalEnergyLimit"]; v != tc.want {
			t.Errorf("%s total energy limit = %s, want %s", tc.method, v, tc.want)
		}
	}
}

func TestWalletChainParameters(t *testing.T) {
	h, b := resourceServer(t)
	const path = "/wallet/getchainparameters"
	for _, method := range []string{"GET", "POST"} {
		data := resourceHTTP(t, h, method, path, "", 200)
		var got struct {
			Params []struct {
				Key   string
				Value int64
			} `json:"chainParameter"`
		}
		if err := json.Unmarshal(data, &got); err != nil || len(got.Params) != 85 {
			t.Fatalf("chain parameters = %s, %v", data, err)
		}
		if got.Params[0].Key != "getMaintenanceTimeInterval" || got.Params[84].Key != "getAllowTvmResourceOptimization" {
			t.Fatal("unexpected Wallet.getChainParameters order")
		}
		values := map[string]int64{}
		for _, param := range got.Params {
			if _, dup := values[param.Key]; dup || param.Key == "" {
				t.Fatalf("invalid parameter %q", param.Key)
			}
			values[param.Key] = param.Value
		}
		for k, v := range map[string]int64{
			"getMaintenanceTimeInterval": 21_600_000, "getEnergyFee": 420, "getTransactionFee": 1000,
			"getTotalEnergyLimit": 12_000, "getTotalEnergyCurrentLimit": 10_000, "getFreeNetLimit": 600,
			"getTotalNetLimit": 1000, "getAllowCancelAllUnfreezeV2": 1, "getUnfreezeDelayDays": 14,
			"getAdaptiveResourceLimitTargetRatio": 2, "getAllowTvmShangHai": 1, "getAllowOptimizeBlackHole": 1,
			"getAllowHardenResourceCalculation": 1, "getAllowTvmResourceOptimization": 1,
		} {
			if value, ok := values[k]; !ok || value != v {
				t.Errorf("%s = %d, present=%v, want %d", k, value, ok, v)
			}
		}
	}
	resourceHTTP(t, h, "PUT", path, "", 405)
	if err := b.st.DB.Put([]byte("p/ENERGY_FEE"), []byte{1}); err != nil {
		t.Fatal(err)
	}
	resourceHTTP(t, h, "GET", path, "", 500)
}
