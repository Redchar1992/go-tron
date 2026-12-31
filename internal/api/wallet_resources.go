package api

import (
	"bytes"
	"encoding/hex"
	"net/http"

	"github.com/Redchar1992/go-tron/internal/block"
	apiProto "github.com/Redchar1992/go-tron/internal/proto/api"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"google.golang.org/protobuf/proto"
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

func (s *Server) readWalletResources(w http.ResponseWriter, f walletJSON, read func(resourceReader) (proto.Message, WalletResourceHead, error)) {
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
	f.write(w, data)
}

func (s *Server) handleAccountResource(w http.ResponseWriter, r *http.Request) {
	f := walletFormat(r)
	addr, invalid := f.parseHTTPAccountTarget(r, true)
	if invalid != nil {
		if invalid.httpCode == http.StatusMethodNotAllowed {
			w.Header().Set("Allow", "GET, POST")
		}
		writeAPIError(w, invalid.httpCode, invalid.message)
		return
	}
	s.readWalletResources(w, f, func(reader resourceReader) (proto.Message, WalletResourceHead, error) {
		// A typed nil for a verified absent account projects to an empty object.
		return reader.LocalAccountResourceAtHead(addr)
	})
}

func (s *Server) handleChainParameters(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		writeAPIError(w, http.StatusMethodNotAllowed, "chain parameters require GET or POST")
		return
	}
	s.readWalletResources(w, walletFormat(r), func(reader resourceReader) (proto.Message, WalletResourceHead, error) {
		return reader.LocalChainParametersAtHead()
	})
}
