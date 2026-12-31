package api

import (
	"bytes"
	"errors"
	"net/http"

	"github.com/Redchar1992/go-tron/internal/actuator"
	"github.com/Redchar1992/go-tron/internal/block"
	apiProto "github.com/Redchar1992/go-tron/internal/proto/api"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ErrSolidTxIndexIncomplete indicates a miss without proof of non-membership.
// Like other solid read failures it maps to 503, never 404.
var ErrSolidTxIndexIncomplete = errors.New("incomplete solid transaction index coverage")

// VerifiedSolidStateReader must pin the verified session, including the index and any
// resource properties, until both the detached result and anchor are read.
// A nil account/resource/transaction with a valid anchor and no error denotes
// verified absence. Missing history or uncertain coverage must return an error.
type VerifiedSolidStateReader interface {
	ReadVerifiedNileSolidAccount([]byte) (*core.Account, WalletResourceHead, error)
	ReadVerifiedNileSolidAccountResource([]byte) (*apiProto.AccountResourceMessage, WalletResourceHead, error)
	ReadVerifiedNileSolidChainParameters() (*core.ChainParameters, WalletResourceHead, error)
	ReadVerifiedNileSolidTransaction([]byte, bool) (*SolidTransaction, WalletResourceHead, error)
}

// SolidTransaction binds an optional receipt to the canonical containing
// block in the same snapshot as the provider's solid anchor.
type SolidTransaction struct {
	Block   *core.Block
	BlockID [block.HashLen]byte
	Info    *core.TransactionInfo
}

func writeSolidError(w http.ResponseWriter, err error) {
	code := http.StatusServiceUnavailable
	switch status.Code(err) {
	case codes.DataLoss:
		code = http.StatusBadGateway
	case codes.OutOfRange, codes.InvalidArgument:
		code = http.StatusBadRequest
	case codes.NotFound:
		code = http.StatusNotFound
	}
	writeAPIError(w, code, status.Convert(err).Message())
}

func solidReadMethod(w http.ResponseWriter, r *http.Request) bool {
	if r.Method == http.MethodGet || r.Method == http.MethodPost {
		return true
	}
	w.Header().Set("Allow", "GET, POST")
	writeAPIError(w, http.StatusMethodNotAllowed, "solid lookup requires GET or POST")
	return false
}

func (s *Server) handleSolidBlock(w http.ResponseWriter, r *http.Request) {
	if !solidReadMethod(w, r) {
		return
	}
	f := walletFormat(r)
	height := latestNileSolidHeight
	var id []byte
	switch r.URL.Path {
	case "/walletsolidity/getnowblock":
		f = walletListFormat(r)
	case "/walletsolidity/getblockbynum":
		target, ok := f.readNileHTTPBlockTarget(w, r, "num")
		if !ok {
			return
		}
		height = target.number
	case "/walletsolidity/getblockbyid":
		target, ok := f.readNileHTTPBlockTarget(w, r, "value")
		if !ok {
			return
		}
		id = target.id
		height = block.NumberFromID(id)
		if height < 0 {
			f.writeBlock(w, nil, walletBlockBadIDHeight)
			return
		}
	}
	b, err := s.loadNileSolidBlock(r.Context(), height)
	if err != nil {
		writeSolidError(w, err)
		return
	}
	if id != nil && !bytes.Equal(id, b.id[:]) {
		f.writeBlock(w, nil, walletBlockConflict)
		return
	}
	if _, err := s.nileWalletCompleteBlockRows(b.block, b.revision); err != nil {
		writeSolidError(w, err)
		return
	}
	f.write(w, b.block)
}

func (s *Server) handleSolidState(w http.ResponseWriter, r *http.Request) {
	if !solidReadMethod(w, r) {
		return
	}
	identity, err := s.rpcNetworkIdentity()
	backend, revision := s.backendBinding()
	reader, ok := backend.(VerifiedSolidStateReader)
	if err != nil || identity == nil || !ok {
		writeSolidError(w, errNileSolidUnavailable)
		return
	}
	// Validate the binding and anchor before interpreting even a missing row.
	valid := func(h WalletResourceHead, readErr error) bool {
		if readErr != nil || r.Context().Err() != nil || s.checkNileWalletBlockRevision(revision) != nil {
			writeSolidError(w, errNileSolidRead)
			return false
		}
		if err := checkSolidAnchor(h, identity.GenesisID); err != nil {
			writeSolidError(w, err)
			return false
		}
		return true
	}
	f := walletFormat(r)
	switch r.URL.Path {
	case "/walletsolidity/getchainparameters":
		params, h, err := reader.ReadVerifiedNileSolidChainParameters()
		if !valid(h, err) {
			return
		}
		if params == nil {
			writeSolidError(w, errNileSolidUnavailable)
			return
		}
		f.write(w, params)
	case "/walletsolidity/getaccount", "/walletsolidity/getaccountresource":
		resource := r.URL.Path == "/walletsolidity/getaccountresource"
		addr, invalid := f.parseHTTPAccountTarget(r, resource)
		if invalid != nil {
			writeAPIError(w, invalid.httpCode, invalid.message)
			return
		}
		if resource {
			msg, h, err := reader.ReadVerifiedNileSolidAccountResource(bytes.Clone(addr))
			if !valid(h, err) {
				return
			}
			if msg == nil {
				writeJSON(w, http.StatusOK, struct{}{})
				return
			}
			f.write(w, msg)
			return
		}
		a, h, err := reader.ReadVerifiedNileSolidAccount(bytes.Clone(addr))
		if !valid(h, err) {
			return
		}
		if a == nil {
			writeAPIError(w, http.StatusNotFound, "account not found")
			return
		}
		if failure := checkNileAccount(a, addr); failure != nil {
			writeAPIError(w, failure.httpCode, failure.message)
			return
		}
		f.write(w, a)
	case "/walletsolidity/gettransactionbyid", "/walletsolidity/gettransactioninfobyid":
		id, ok := f.readNileHTTPTransactionID(w, r)
		if !ok {
			return
		}
		receipt := r.URL.Path == "/walletsolidity/gettransactioninfobyid"
		row, h, err := reader.ReadVerifiedNileSolidTransaction(bytes.Clone(id), receipt)
		if !valid(h, err) {
			return
		}
		if row == nil {
			writeAPIError(w, http.StatusNotFound, "transaction not found")
			return
		}
		if err := checkSolidTarget(h, identity.GenesisID, block.Number(row.Block), row.Block, row.BlockID); err != nil {
			writeSolidError(w, err)
			return
		}
		if _, failure := s.checkNileWalletBlockBody(row.Block, revision); failure != nil {
			writeAPIError(w, failure.httpCode, failure.message)
			return
		}
		for _, tx := range row.Block.GetTransactions() {
			if !bytes.Equal(actuator.TxID(tx), id) {
				continue
			}
			if !receipt {
				f.write(w, tx)
				return
			}
			snapshot := nileReceiptSnapshot{info: row.Info, header: row.Block.GetBlockHeader().GetRawData(), withHeader: true}
			info, failure := snapshot.walletReceipt(id, identity.GenesisID)
			if failure != nil {
				writeAPIError(w, failure.httpCode, failure.message)
				return
			}
			f.write(w, info)
			return
		}
		writeSolidError(w, errNileSolidConflict)
	}
}
