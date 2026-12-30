package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/Redchar1992/go-tron/internal/node"
)

func balanceHistoryEndpoint(origin string) (string, error) {
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" ||
		u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return "", errors.New("--lite-balance-url requires an HTTP(S) origin without credentials, path or query")
	}
	u.Path = "/wallet/getaccountbalance"
	return u.String(), nil
}

// The monitor runs in the CLI's signal wait loop. Neither network latency
// nor the reference node's answer participates in block admission.
func monitorSolidBalances(ctx context.Context, log *slog.Logger, m *node.Manager, endpoint string) {
	client := &http.Client{
		Timeout:       5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	var lastID [32]byte
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			sample, err := m.SampleSolidBalance()
			if err != nil {
				log.Warn("lite balance unverified", "err", err)
				continue
			}
			if sample.BlockID == lastID {
				continue
			}
			if compareSolidBalance(ctx, log, client, endpoint, sample) {
				lastID = sample.BlockID
			}
		}
	}
}

func compareSolidBalance(ctx context.Context, log *slog.Logger, client *http.Client, endpoint string, sample node.SolidBalanceSample) bool {
	log = log.With("height", sample.Height, "blockID", hex.EncodeToString(sample.BlockID[:]), "account", sample.Account.Hex())
	remote, err := referenceBalance(ctx, client, endpoint, sample)
	if err != nil {
		if ctx.Err() == nil {
			log.Warn("lite balance unverified", "err", err)
		}
		return false
	}
	if sample.SUN != remote {
		log.Error("lite balance mismatch", "localSUN", sample.SUN, "referenceSUN", remote)
	} else {
		log.Info("lite balance sample matched", "balanceSUN", remote)
	}
	return true
}

// getaccountbalance can return an earlier change point, or zero for
// missing history. Require the exact height and all 32 bytes of the ID.
func referenceBalance(ctx context.Context, client *http.Client, endpoint string, sample node.SolidBalanceSample) (int64, error) {
	body, err := json.Marshal(map[string]any{
		"account_identifier": map[string]string{"address": sample.Account.Hex()},
		"block_identifier":   map[string]any{"number": sample.Height, "hash": hex.EncodeToString(sample.BlockID[:])},
		"visible":            false,
	})
	if err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("balance history HTTP %d", resp.StatusCode)
	}
	const limit = 4096
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(raw) > limit {
		return 0, errors.New("unreadable or oversized balance response")
	}
	var amount, height json.Number
	var identifier json.RawMessage
	var hash string
	if !readBalanceObject(raw, map[string]any{"balance": &amount, "block_identifier": &identifier}) ||
		!readBalanceObject(identifier, map[string]any{"number": &height, "hash": &hash}) {
		return 0, errors.New("invalid balance response or missing history")
	}
	number, err := height.Int64()
	id, hashErr := hex.DecodeString(hash)
	if err != nil || number != sample.Height || hashErr != nil || !bytes.Equal(id, sample.BlockID[:]) {
		return 0, errors.New("balance trace does not identify the sampled solid block")
	}
	balance, err := amount.Int64()
	if err != nil || balance == 0 {
		return 0, errors.New("invalid or unconfirmed zero reference balance")
	}
	return balance, nil
}

// Consume each expected field exactly once. A standard struct decode can
// silently merge two different block identifiers or overwrite a balance.
func readBalanceObject(raw []byte, fields map[string]any) bool {
	d := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return false
	}
	for d.More() {
		tok, err := d.Token()
		key, ok := tok.(string)
		if err != nil || !ok || fields[key] == nil || d.Decode(fields[key]) != nil {
			return false
		}
		delete(fields, key)
	}
	end, err := d.Token()
	return err == nil && end == json.Delim('}') && len(fields) == 0 && d.Decode(new(any)) == io.EOF
}
