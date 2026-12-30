package api

import (
	"bytes"
	"encoding/hex"
	"maps"
	"net/http"
	"slices"

	"github.com/Redchar1992/go-tron/internal/block"
	apiProto "github.com/Redchar1992/go-tron/internal/proto/api"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

// WalletResourceHead is captured under the same chain lock as the data.
// An account and its quotas must never come from different blocks.
type WalletResourceHead struct {
	Header        *core.BlockHeaderRaw
	ID, GenesisID [block.HashLen]byte
}

type resourceReader interface {
	LocalAccountResourceAtHead([]byte) (*apiProto.AccountResourceMessage, WalletResourceHead, error)
	LocalChainParametersAtHead() (*core.ChainParameters, WalletResourceHead, error)
}

func (s *Server) readWalletResources(w http.ResponseWriter, read func(resourceReader) (any, WalletResourceHead, error)) {
	q, failure := s.walletAccountReader()
	if failure != nil {
		writeAPIError(w, failure.httpCode, failure.message)
		return
	}
	reader, ok := q.backend.(resourceReader)
	if !ok {
		writeAPIError(w, http.StatusServiceUnavailable, "wallet resource state is unavailable")
		return
	}
	data, head, err := read(reader)
	if _, revision := s.backendBinding(); revision != q.revision {
		writeAPIError(w, http.StatusServiceUnavailable, "wallet state source changed during lookup")
		return
	}
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "could not read wallet resource state")
		return
	}
	if head.Header == nil {
		writeAPIError(w, http.StatusServiceUnavailable, "wallet resource head is unavailable")
		return
	}
	if q.checked {
		id, err := checkedNileHeaderID(head.Header)
		if err != nil || !bytes.Equal(head.ID[:], id) || hex.EncodeToString(head.GenesisID[:]) != s.expectedGenesisID() || s.checkHeaderAnchor(head.Header, id) != nil {
			writeAPIError(w, http.StatusBadGateway, "wallet resource head does not match local chain")
			return
		}
	}
	writeJSON(w, http.StatusOK, data)
}

// java-tron's JsonFormat renders protobuf maps as repeated entry messages
// and long fields as JSON numbers. Keep the asset order deterministic.
type assetNetEntry struct {
	Key   string `json:"key"`
	Value int64  `json:"value"`
}

func assetNetEntries(values map[string]int64) []assetNetEntry {
	out := make([]assetNetEntry, 0, len(values))
	for _, k := range slices.Sorted(maps.Keys(values)) {
		out = append(out, assetNetEntry{k, values[k]})
	}
	return out
}

func (s *Server) handleAccountResource(w http.ResponseWriter, r *http.Request) {
	addr, invalid := parseNileHTTPAccountTarget(r)
	if invalid != nil {
		if invalid.httpCode == http.StatusMethodNotAllowed {
			w.Header().Set("Allow", "GET, POST")
		}
		writeAPIError(w, invalid.httpCode, invalid.message)
		return
	}
	s.readWalletResources(w, func(reader resourceReader) (any, WalletResourceHead, error) {
		msg, head, err := reader.LocalAccountResourceAtHead(addr)
		if msg == nil || err != nil {
			// A verified absent account is an empty object in GetAccountResourceServlet.
			return struct{}{}, head, err
		}
		return struct {
			*apiProto.AccountResourceMessage
			AssetNetUsed  []assetNetEntry `json:"assetNetUsed,omitempty"`
			AssetNetLimit []assetNetEntry `json:"assetNetLimit,omitempty"`
		}{msg, assetNetEntries(msg.AssetNetUsed), assetNetEntries(msg.AssetNetLimit)}, head, nil
	})
}

func (s *Server) handleChainParameters(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		writeAPIError(w, http.StatusMethodNotAllowed, "chain parameters require GET or POST")
		return
	}
	s.readWalletResources(w, func(reader resourceReader) (any, WalletResourceHead, error) {
		return reader.LocalChainParametersAtHead()
	})
}
