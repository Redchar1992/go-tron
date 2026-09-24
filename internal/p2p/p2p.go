// Package p2p provides a bounded block-sync transport for go-tron nodes. The wire format
// is deliberately versioned and length-framed so malformed peers cannot allocate unbounded
// buffers. It is an internal go-tron bootstrap protocol, not yet the java-tron libp2p wire
// protocol; java-tron conformance remains a later production gate.
package p2p

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/config"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

const (
	frameHello byte = iota + 1
	frameGetChain
	frameChain
	frameError
	frameTransaction

	protocolMagic      = "GTS1"
	maxFrameSize       = 64 << 20
	maxChainBlocks     = 256
	maxTransactionSize = 4 << 20
)

// Backend is the chain surface needed by block sync. ChainFrom returns an ancestor-first
// batch ending at tip, bounded by limit, and PushBlock applies each block through normal
// validation/fork/fee processing.
type Backend interface {
	HeadBlock() *core.Block
	PushBlock(*core.Block) error
	ChainFrom([]byte, int) ([]*core.Block, error)
}

// TransactionBackend is optional. Nodes that expose a signed transaction pool can relay
// bounded transaction protobufs after the hello handshake; block-only backends remain
// compatible with the sync transport.
type TransactionBackend interface {
	PushTransaction(*core.Transaction) ([]byte, error)
	PendingTransactions() []*core.Transaction
}

// Service is the P2P listener and outbound sync dialer.
type Service struct {
	cfg *config.Net
	log *slog.Logger

	mu       sync.Mutex
	backend  Backend
	listener net.Listener
	addr     string
	closed   bool
	peers    map[net.Conn]*peer
	knownTx  map[string]struct{}
	wg       sync.WaitGroup
	pushMu   sync.Mutex
}

type peer struct {
	conn   net.Conn
	writeM sync.Mutex
	remote hello
}

type hello struct {
	version uint32
	number  int64
	id      []byte
}

// New constructs a P2P service.
func New(cfg *config.Net, log *slog.Logger) *Service {
	return &Service{cfg: cfg, log: log, peers: make(map[net.Conn]*peer), knownTx: make(map[string]struct{})}
}

// SetBackend attaches the chain manager. It must be set before accepting peers.
func (s *Service) SetBackend(b Backend) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.backend = b
}

// Start binds the configured listener. Port 0 is supported for tests and ephemeral nodes.
func (s *Service) Start(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.listener != nil {
		return errors.New("p2p: already started")
	}
	ln, err := net.Listen("tcp", net.JoinHostPort("", fmt.Sprint(s.cfg.P2PPort)))
	if err != nil {
		return fmt.Errorf("p2p: listen: %w", err)
	}
	s.listener, s.addr, s.closed = ln, ln.Addr().String(), false
	s.wg.Add(1)
	go s.acceptLoop(ln)
	// Node owns the lifecycle and calls Stop explicitly. We intentionally do not spawn a
	// context watcher here: Stop waits for peer goroutines, and a watcher counted in the same
	// WaitGroup would otherwise deadlock while waiting for itself.
	_ = ctx
	s.log.Info("p2p: started", "addr", s.addr, "version", s.cfg.P2PVersion,
		"protocol", protocolMagic)
	return nil
}

func (s *Service) acceptLoop(ln net.Listener) {
	defer s.wg.Done()
	for {
		conn, err := ln.Accept()
		if err != nil {
			s.mu.Lock()
			closed := s.closed
			s.mu.Unlock()
			if !closed {
				s.log.Error("p2p: accept", "err", err)
			}
			return
		}
		s.startPeer(conn)
	}
}

// Connect opens an outbound peer and starts bidirectional hello/chain exchange.
func (s *Service) Connect(ctx context.Context, addr string) error {
	d := net.Dialer{Timeout: 5 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return fmt.Errorf("p2p: dial %s: %w", addr, err)
	}
	s.startPeer(conn)
	return nil
}

func (s *Service) startPeer(conn net.Conn) {
	p := &peer{conn: conn}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		_ = conn.Close()
		return
	}
	s.peers[conn] = p
	s.mu.Unlock()
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer s.removePeer(p)
		if err := s.runPeer(p); err != nil && !errors.Is(err, net.ErrClosed) && !errors.Is(err, io.EOF) {
			s.log.Debug("p2p: peer closed", "remote", conn.RemoteAddr().String(), "err", err)
		}
	}()
}

func (s *Service) removePeer(p *peer) {
	s.mu.Lock()
	delete(s.peers, p.conn)
	s.mu.Unlock()
	_ = p.conn.Close()
}

func (s *Service) runPeer(p *peer) error {
	if err := s.sendHello(p); err != nil {
		return err
	}
	r := bufio.NewReaderSize(p.conn, 64<<10)
	for {
		typ, payload, err := readFrame(r)
		if err != nil {
			return err
		}
		switch typ {
		case frameHello:
			if err := s.handleHello(p, payload); err != nil {
				_ = s.sendFrame(p, frameError, []byte(err.Error()))
				return err
			}
		case frameGetChain:
			if err := s.handleGetChain(p, payload); err != nil {
				_ = s.sendFrame(p, frameError, []byte(err.Error()))
			}
		case frameChain:
			if err := s.handleChain(p, payload); err != nil {
				_ = s.sendFrame(p, frameError, []byte(err.Error()))
				return err
			}
		case frameTransaction:
			if err := s.handleTransaction(p, payload); err != nil {
				s.log.Debug("p2p: rejected transaction", "remote", p.conn.RemoteAddr().String(), "err", err)
			}
		case frameError:
			return fmt.Errorf("remote: %s", string(payload))
		default:
			return fmt.Errorf("p2p: unknown frame type %d", typ)
		}
	}
}

func (s *Service) sendHello(p *peer) error {
	h := hello{version: uint32(s.cfg.P2PVersion)}
	if b := s.backendSnapshot(); b != nil {
		if head := b.HeadBlock(); head != nil {
			h.number = head.GetBlockHeader().GetRawData().GetNumber()
			if id, err := blockID(head); err == nil {
				h.id = id
			}
		}
	}
	buf := make([]byte, 4+4+8+32)
	copy(buf[:4], protocolMagic)
	binary.BigEndian.PutUint32(buf[4:8], h.version)
	binary.BigEndian.PutUint64(buf[8:16], uint64(h.number))
	copy(buf[16:], h.id)
	return s.sendFrame(p, frameHello, buf)
}

func (s *Service) handleHello(p *peer, payload []byte) error {
	if len(payload) != 4+4+8+32 || string(payload[:4]) != protocolMagic {
		return errors.New("p2p: invalid hello")
	}
	p.remote = hello{
		version: binary.BigEndian.Uint32(payload[4:8]),
		number:  int64(binary.BigEndian.Uint64(payload[8:16])),
		id:      append([]byte(nil), payload[16:]...),
	}
	if p.remote.version != uint32(s.cfg.P2PVersion) {
		return fmt.Errorf("p2p: protocol version %d != %d", p.remote.version, s.cfg.P2PVersion)
	}
	if b := s.backendSnapshot(); b != nil {
		if head := b.HeadBlock(); head == nil || p.remote.number > head.GetBlockHeader().GetRawData().GetNumber() ||
			(p.remote.number == head.GetBlockHeader().GetRawData().GetNumber() && len(p.remote.id) == block.HashLen && !bytesEqual(p.remote.id, mustBlockID(head))) {
			return s.sendGetChain(p, p.remote.id, maxChainBlocks)
		}
	}
	if err := s.sendPendingTransactions(p); err != nil {
		return err
	}
	return nil
}

func (s *Service) sendPendingTransactions(p *peer) error {
	b := s.backendSnapshot()
	tb, ok := b.(TransactionBackend)
	if !ok {
		return nil
	}
	for _, tx := range tb.PendingTransactions() {
		encoded, err := proto.Marshal(tx)
		if err != nil {
			return err
		}
		if len(encoded) == 0 || len(encoded) > maxTransactionSize {
			return errors.New("p2p: transaction exceeds frame limit")
		}
		if err := s.sendFrame(p, frameTransaction, encoded); err != nil {
			return err
		}
	}
	return nil
}

// BroadcastTransaction relays one locally admitted transaction to all connected peers. The
// service de-duplicates by serialized protobuf bytes so a multi-peer loop cannot amplify a
// transaction indefinitely; the bounded map is reset on restart with the process.
func (s *Service) BroadcastTransaction(tx *core.Transaction) {
	if tx == nil {
		return
	}
	encoded, err := proto.Marshal(tx)
	if err != nil || len(encoded) == 0 || len(encoded) > maxTransactionSize {
		return
	}
	if !s.markTransaction(encoded) {
		return
	}
	s.broadcastTransaction(encoded, nil)
}

func (s *Service) broadcastTransaction(payload []byte, skip *peer) {
	s.mu.Lock()
	peers := make([]*peer, 0, len(s.peers))
	for _, candidate := range s.peers {
		if candidate != skip {
			peers = append(peers, candidate)
		}
	}
	s.mu.Unlock()
	for _, candidate := range peers {
		if err := s.sendFrame(candidate, frameTransaction, payload); err != nil {
			_ = candidate.conn.Close()
		}
	}
}

func (s *Service) markTransaction(payload []byte) bool {
	key := string(payload)
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.knownTx[key]; exists {
		return false
	}
	// Keep the relay cache bounded independently from the transaction pool. Evicting one
	// arbitrary key is safe: a duplicate may be relayed again, but never accepted twice by
	// Manager's tx-id keyed pool.
	if len(s.knownTx) >= 8192 {
		for old := range s.knownTx {
			delete(s.knownTx, old)
			break
		}
	}
	s.knownTx[key] = struct{}{}
	return true
}

func (s *Service) sendGetChain(p *peer, id []byte, limit int) error {
	if len(id) != 32 {
		return errors.New("p2p: get-chain id must be 32 bytes")
	}
	if limit <= 0 || limit > maxChainBlocks {
		limit = maxChainBlocks
	}
	payload := make([]byte, 36)
	copy(payload, id)
	binary.BigEndian.PutUint32(payload[32:], uint32(limit))
	return s.sendFrame(p, frameGetChain, payload)
}

func (s *Service) handleGetChain(p *peer, payload []byte) error {
	if len(payload) != 36 {
		return errors.New("p2p: invalid get-chain payload")
	}
	limit := int(binary.BigEndian.Uint32(payload[32:]))
	if limit <= 0 || limit > maxChainBlocks {
		return errors.New("p2p: invalid get-chain limit")
	}
	b := s.backendSnapshot()
	if b == nil {
		return errors.New("p2p: chain backend is not ready")
	}
	blocks, err := b.ChainFrom(payload[:32], limit)
	if err != nil {
		return err
	}
	var out []byte
	count := make([]byte, 4)
	binary.BigEndian.PutUint32(count, uint32(len(blocks)))
	out = append(out, count...)
	for _, candidate := range blocks {
		encoded, err := proto.Marshal(candidate)
		if err != nil {
			return err
		}
		if len(encoded) > maxFrameSize {
			return errors.New("p2p: block exceeds frame limit")
		}
		var n [4]byte
		binary.BigEndian.PutUint32(n[:], uint32(len(encoded)))
		out = append(out, n[:]...)
		out = append(out, encoded...)
	}
	return s.sendFrame(p, frameChain, out)
}

func (s *Service) handleChain(p *peer, payload []byte) error {
	if len(payload) < 4 {
		return errors.New("p2p: invalid chain payload")
	}
	count := int(binary.BigEndian.Uint32(payload[:4]))
	if count < 0 || count > maxChainBlocks {
		return errors.New("p2p: invalid chain count")
	}
	offset := 4
	for i := 0; i < count; i++ {
		if offset+4 > len(payload) {
			return errors.New("p2p: truncated chain block length")
		}
		n := int(binary.BigEndian.Uint32(payload[offset : offset+4]))
		offset += 4
		if n <= 0 || n > maxFrameSize || offset+n > len(payload) {
			return errors.New("p2p: invalid chain block size")
		}
		candidate := new(core.Block)
		if err := proto.Unmarshal(payload[offset:offset+n], candidate); err != nil {
			return fmt.Errorf("p2p: decode block %d: %w", i, err)
		}
		offset += n
		b := s.backendSnapshot()
		if b == nil {
			return errors.New("p2p: chain backend is not ready")
		}
		s.pushMu.Lock()
		err := b.PushBlock(candidate)
		s.pushMu.Unlock()
		if err != nil {
			return fmt.Errorf("p2p: apply synced block %d: %w", i, err)
		}
	}
	if offset != len(payload) {
		return errors.New("p2p: trailing chain payload")
	}
	// A bounded response may not reach the remote tip. Re-send our hello so the peer can
	// request the next ancestor-first window without requiring a reconnect.
	if err := s.sendHello(p); err != nil {
		return err
	}
	return nil
}

func (s *Service) handleTransaction(source *peer, payload []byte) error {
	if len(payload) == 0 || len(payload) > maxTransactionSize {
		return errors.New("p2p: invalid transaction size")
	}
	tx := new(core.Transaction)
	if err := proto.Unmarshal(payload, tx); err != nil {
		return fmt.Errorf("p2p: decode transaction: %w", err)
	}
	b := s.backendSnapshot()
	tb, ok := b.(TransactionBackend)
	if !ok {
		return errors.New("p2p: transaction backend is not ready")
	}
	if _, err := tb.PushTransaction(tx); err != nil {
		return fmt.Errorf("p2p: accept transaction: %w", err)
	}
	if s.markTransaction(payload) {
		s.broadcastTransaction(payload, source)
	}
	return nil
}

func (s *Service) sendFrame(p *peer, typ byte, payload []byte) error {
	if len(payload)+1 > maxFrameSize {
		return errors.New("p2p: frame too large")
	}
	var header [5]byte
	binary.BigEndian.PutUint32(header[:4], uint32(len(payload)+1))
	header[4] = typ
	p.writeM.Lock()
	defer p.writeM.Unlock()
	if _, err := p.conn.Write(header[:]); err != nil {
		return err
	}
	_, err := p.conn.Write(payload)
	return err
}

func readFrame(r *bufio.Reader) (byte, []byte, error) {
	var header [4]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return 0, nil, err
	}
	n := int(binary.BigEndian.Uint32(header[:]))
	if n < 1 || n > maxFrameSize {
		return 0, nil, errors.New("p2p: invalid frame size")
	}
	payload := make([]byte, n)
	if _, err := io.ReadFull(r, payload); err != nil {
		return 0, nil, err
	}
	return payload[0], payload[1:], nil
}

func (s *Service) backendSnapshot() Backend {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.backend
}

// Addr returns the bound listener address, or empty before Start/after Stop.
func (s *Service) Addr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.addr
}

// Stop closes the listener and all peers. It is idempotent.
func (s *Service) Stop() error {
	s.mu.Lock()
	if s.closed && s.listener == nil {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	ln := s.listener
	s.listener, s.addr = nil, ""
	peers := make([]net.Conn, 0, len(s.peers))
	for conn := range s.peers {
		peers = append(peers, conn)
	}
	s.mu.Unlock()
	if ln != nil {
		_ = ln.Close()
	}
	for _, conn := range peers {
		_ = conn.Close()
	}
	s.wg.Wait()
	s.log.Info("p2p: stopped")
	return nil
}

func blockID(b *core.Block) ([]byte, error) {
	return block.ID(b)
}

func mustBlockID(b *core.Block) []byte {
	id, _ := blockID(b)
	return id
}

func bytesEqual(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
