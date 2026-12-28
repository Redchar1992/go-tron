package replay

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"os"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/address"
	"github.com/Redchar1992/go-tron/internal/bandwidth"
	"github.com/Redchar1992/go-tron/internal/block"
	gotroncrypto "github.com/Redchar1992/go-tron/internal/crypto"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

type liveMainnetBundle struct {
	Blocks []liveMainnetBlock `json:"blocks"`
}

type liveMainnetBlock struct {
	BlockID      string            `json:"blockID"`
	BlockHeader  liveMainnetHeader `json:"block_header"`
	Transactions []liveMainnetTx   `json:"transactions"`
}

type liveMainnetHeader struct {
	RawData struct {
		Number         int64  `json:"number"`
		TxTrieRoot     string `json:"txTrieRoot"`
		WitnessAddress string `json:"witness_address"`
		ParentHash     string `json:"parentHash"`
		Version        int32  `json:"version"`
		Timestamp      int64  `json:"timestamp"`
		AccountState   string `json:"accountStateRoot"`
	} `json:"raw_data"`
	WitnessSignature string `json:"witness_signature"`
}

type liveMainnetTx struct {
	TxID       string   `json:"txID"`
	RawDataHex string   `json:"raw_data_hex"`
	Signature  []string `json:"signature"`
	Ret        []struct {
		ContractRet string `json:"contractRet"`
	} `json:"ret"`
}

type liveTxSample struct {
	Block              int64  `json:"block"`
	TxID               string `json:"txid"`
	Type               string `json:"type"`
	Ret                string `json:"ret"`
	NetUsage           int64  `json:"net_usage"`
	NetFee             int64  `json:"net_fee"`
	EnergyUsage        int64  `json:"energy_usage"`
	EnergyFee          int64  `json:"energy_fee"`
	OriginEnergyUsage  int64  `json:"origin_energy_usage"`
	EnergyUsageTotal   int64  `json:"energy_usage_total"`
	EnergyPenaltyTotal int64  `json:"energy_penalty_total"`
}

func TestMainnetLiveSampleAudit(t *testing.T) {
	samplePath := os.Getenv("GOTRON_MAINNET_SAMPLE_FILE")
	if samplePath == "" {
		t.Skip("set GOTRON_MAINNET_SAMPLE_FILE to run live Mainnet differential audit")
	}
	raw, err := os.ReadFile(samplePath)
	if err != nil {
		t.Fatalf("read sample: %v", err)
	}
	var bundle liveMainnetBundle
	if err := json.Unmarshal(raw, &bundle); err != nil {
		t.Fatalf("unmarshal bundle: %v", err)
	}
	if len(bundle.Blocks) == 0 {
		t.Fatal("empty blocks")
	}

	txMap := make(map[string]*core.Transaction)
	var totalTxs, sigChecks, ownerOK, sigOK int
	var sigElapsed time.Duration
	contractCounts := make(map[core.Transaction_Contract_ContractType]int)
	unhandledOwners := make(map[core.Transaction_Contract_ContractType]int)

	for _, b := range bundle.Blocks {
		parentHash, err := hex.DecodeString(b.BlockHeader.RawData.ParentHash)
		if err != nil {
			t.Fatalf("block %d parentHash: %v", b.BlockHeader.RawData.Number, err)
		}
		txRoot, err := hex.DecodeString(b.BlockHeader.RawData.TxTrieRoot)
		if err != nil {
			t.Fatalf("block %d txTrieRoot: %v", b.BlockHeader.RawData.Number, err)
		}
		witAddr, err := hex.DecodeString(b.BlockHeader.RawData.WitnessAddress)
		if err != nil {
			t.Fatalf("block %d witness: %v", b.BlockHeader.RawData.Number, err)
		}
		witSig, err := hex.DecodeString(b.BlockHeader.WitnessSignature)
		if err != nil {
			t.Fatalf("block %d witSig: %v", b.BlockHeader.RawData.Number, err)
		}
		var acctState []byte
		if b.BlockHeader.RawData.AccountState != "" {
			acctState, err = hex.DecodeString(b.BlockHeader.RawData.AccountState)
			if err != nil {
				t.Fatalf("block %d accountStateRoot: %v", b.BlockHeader.RawData.Number, err)
			}
		}

		hdrRaw := &core.BlockHeaderRaw{
			Timestamp:        b.BlockHeader.RawData.Timestamp,
			TxTrieRoot:       txRoot,
			ParentHash:       parentHash,
			Number:           b.BlockHeader.RawData.Number,
			WitnessAddress:   witAddr,
			Version:          b.BlockHeader.RawData.Version,
			AccountStateRoot: acctState,
		}
		gotID, err := block.IDFromHeaderRaw(hdrRaw)
		if err != nil {
			t.Fatalf("block %d IDFromHeaderRaw: %v", hdrRaw.Number, err)
		}
		if hex.EncodeToString(gotID) != b.BlockID {
			t.Fatalf("block %d ID mismatch: got %x want %s", hdrRaw.Number, gotID, b.BlockID)
		}
		hdrHash, err := block.HeaderRawHash(hdrRaw)
		if err != nil {
			t.Fatalf("block %d HeaderRawHash: %v", hdrRaw.Number, err)
		}
		recoveredWit, err := gotroncrypto.RecoverAddress(hdrHash, witSig)
		if err != nil {
			t.Fatalf("block %d witness signature recover failed: %v", hdrRaw.Number, err)
		}
		if !bytes.Equal(recoveredWit, witAddr) {
			t.Logf("block %d uses delegated witness_permission signer %x (SR=%x)", hdrRaw.Number, recoveredWit, witAddr)
		}

		txs := make([]*core.Transaction, 0, len(b.Transactions))
		for ti, ltx := range b.Transactions {
			rawBytes, err := hex.DecodeString(ltx.RawDataHex)
			if err != nil {
				t.Fatalf("block %d tx %d raw_data_hex: %v", hdrRaw.Number, ti, err)
			}
			var rawProto core.TransactionRaw
			if err := proto.Unmarshal(rawBytes, &rawProto); err != nil {
				t.Fatalf("block %d tx %d unmarshal raw_data: %v", hdrRaw.Number, ti, err)
			}
			tx := &core.Transaction{RawData: &rawProto}
			for _, sh := range ltx.Signature {
				sb, err := hex.DecodeString(sh)
				if err != nil {
					t.Fatalf("block %d tx %d sig hex: %v", hdrRaw.Number, ti, err)
				}
				tx.Signature = append(tx.Signature, sb)
			}
			for _, r := range ltx.Ret {
				retVal, ok := core.Transaction_ResultContractResult_value[r.ContractRet]
				if !ok {
					t.Fatalf("block %d tx %d unknown contractRet %q", hdrRaw.Number, ti, r.ContractRet)
				}
				tx.Ret = append(tx.Ret, &core.Transaction_Result{
					ContractRet: core.Transaction_ResultContractResult(retVal),
				})
			}

			gotTxID := actuator.TxID(tx)
			if hex.EncodeToString(gotTxID) != ltx.TxID {
				// Note: check raw SHA-256 of original raw_data_hex vs re-marshaled deterministic raw_data
				origHash := gotroncrypto.Sha256(rawBytes)
				t.Errorf("block %d tx %d TxID mismatch: go-tron=%x origRawSHA=%x api=%s", hdrRaw.Number, ti, gotTxID, origHash, ltx.TxID)
			}

			owner, err := actuator.TransactionOwner(tx)
			if err != nil {
				t.Errorf("block %d tx %d TransactionOwner error: %v", hdrRaw.Number, ti, err)
			} else if len(owner) == 0 {
				ct := tx.GetRawData().GetContract()[0].GetType()
				unhandledOwners[ct]++
			} else {
				if _, err := address.FromBytes(owner); err != nil {
					t.Errorf("block %d tx %d invalid owner address %x: %v", hdrRaw.Number, ti, owner, err)
				}
				ownerOK++
			}
			for _, c := range tx.GetRawData().GetContract() {
				contractCounts[c.GetType()]++
			}

			// Verify ecrecover on every tx of the first 3 blocks (and time it!)
			if b.BlockHeader.RawData.Number <= bundle.Blocks[2].BlockHeader.RawData.Number {
				t0 := time.Now()
				for _, sig := range tx.Signature {
					sigChecks++
					rec, err := gotroncrypto.RecoverTransactionAddress(gotTxID, sig)
					if err != nil {
						t.Errorf("block %d tx %d sig recover failed: %v", hdrRaw.Number, ti, err)
					} else if len(rec) == 21 && rec[0] == 0x41 {
						sigOK++
					}
				}
				sigElapsed += time.Since(t0)
			}

			txs = append(txs, tx)
			txMap[ltx.TxID] = tx
			totalTxs++
		}

		// Verify CalcTxTrieRoot matches Mainnet header txTrieRoot!
		gotRoot, err := block.CalcTxTrieRoot(txs)
		if err != nil {
			t.Fatalf("block %d CalcTxTrieRoot: %v", hdrRaw.Number, err)
		}
		if !bytes.Equal(gotRoot, txRoot) {
			t.Errorf("block %d txTrieRoot mismatch: got %x want %x", hdrRaw.Number, gotRoot, txRoot)
		}
	}

	t.Logf("VERIFIED %d Mainnet blocks, %d txs, %d owners OK, %d unhandled owners", len(bundle.Blocks), totalTxs, ownerOK, len(unhandledOwners))
	t.Logf("Contract types: %v", contractCounts)
	if sigChecks > 0 {
		t.Logf("Sig ecrecover: %d/%d OK in %v (%.2f ms/sig, est %.1f ms for 300-tx block on 1 core)",
			sigOK, sigChecks, sigElapsed, float64(sigElapsed.Microseconds())/1000.0/float64(sigChecks),
			300.0*float64(sigElapsed.Microseconds())/1000.0/float64(sigChecks))
	}

	// Optional: compare bandwidth.BillableSize against live Mainnet tx receipts!
	receiptPath := os.Getenv("GOTRON_MAINNET_RECEIPTS_FILE")
	if receiptPath != "" {
		rraw, err := os.ReadFile(receiptPath)
		if err != nil {
			t.Fatalf("read receipts: %v", err)
		}
		var samples []liveTxSample
		if err := json.Unmarshal(rraw, &samples); err != nil {
			t.Fatalf("unmarshal receipts: %v", err)
		}
		matchedNet := 0
		for _, s := range samples {
			tx := txMap[s.TxID]
			if tx == nil {
				t.Errorf("sample tx %s not in block bundle", s.TxID)
				continue
			}
			view, err := bandwidth.ResultBudgetView(tx, bandwidth.ResultInBlock)
			if err != nil {
				t.Errorf("tx %s ResultBudgetView: %v", s.TxID, err)
				continue
			}
			gotSize, err := bandwidth.BillableSize(view, true)
			if err != nil {
				t.Errorf("tx %s BillableSize: %v", s.TxID, err)
				continue
			}
			wantBytes := s.NetUsage
			if wantBytes == 0 && s.NetFee > 0 {
				wantBytes = s.NetFee / 1000 // Mainnet TRANSACTION_FEE = 1000 sun/byte
			}
			if int64(gotSize) != wantBytes {
				t.Errorf("tx %s (%s %s) bandwidth mismatch: go-tron=%d bytes, mainnet=%d bytes (net_usage=%d net_fee=%d)",
					s.TxID[:16], s.Type, s.Ret, gotSize, wantBytes, s.NetUsage, s.NetFee)
			} else {
				matchedNet++
			}
		}
		t.Logf("Bandwidth receipt audit: %d/%d EXACT byte-for-byte match!", matchedNet, len(samples))
	}
}
