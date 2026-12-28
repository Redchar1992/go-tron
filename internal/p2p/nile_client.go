package p2p

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/Redchar1992/go-tron/internal/block"
	"github.com/Redchar1992/go-tron/internal/block/txidentity"
	"github.com/Redchar1992/go-tron/internal/p2p/nilewire"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

const (
	defaultNileBatchSize        = 50
	defaultMainnetBatchSize     = 10
	defaultNileMaxHeight        = int64(200_000_000)
	defaultNileDialTimeout      = 4 * time.Second
	defaultNileHandshakeTimeout = 10 * time.Second
	defaultNileIOTimeout        = 15 * time.Second
	defaultNileFollowIdle       = 25 * time.Second
	defaultNileRetryDelay       = 2 * time.Second
	defaultDNSRefreshInterval   = 5 * time.Minute
	defaultDNSMaxPeersPerTree   = 64
	maxDynamicPeerPoolSize      = 128
	maxSkippedBroadcastFrames   = 2048
)

// NileSyncBackend is the local chain surface required by NileSyncClient.
// Snapshot, CanonicalID, CheckRevision and HasRetainedBlocks provide a
// consistent revision-pinned view; PushBlock serially validates and commits
// each downloaded block into the local Manager.
type NileSyncBackend interface {
	NileHelloChainView
	PushBlock(*core.Block) error
}

// NileClientConfig configures a live outbound TRON java-tron P2P sync client
// (supporting both TRON Mainnet and Nile via Network).
type NileClientConfig struct {
	Network            SyncNetwork
	Peers              []string
	DNSTrees           []string
	DNSRefreshInterval time.Duration
	DNSResolver        TXTResolver
	DNSAllowPrivateIPs bool
	LocalIP            string
	LocalPort          uint16
	LocalNodeID        [nilewire.HelloNodeIDSize]byte
	BatchSize          int
	MaxHeight          int64
	DialTimeout        time.Duration
	HandshakeTimeout   time.Duration
	IOTimeout          time.Duration
	FollowIdleTimeout  time.Duration
	RetryDelay         time.Duration
	// MaxSyncRounds stops the client cleanly after applying this many catch-up
	// or live batches (0 = run continuously until Stop or ctx cancellation).
	MaxSyncRounds int
	// MaxLiveBlocks stops the client cleanly after applying this many live
	// head-following blocks received via 0x06 INVENTORY or direct 0x02 BLOCK.
	MaxLiveBlocks int
	// Dial overrides TCP dialing (used by deterministic in-memory tests).
	Dial    func(ctx context.Context, addr string) (net.Conn, error)
	OnBatch func(peer string, applied int, headNum int64, headID [block.HashLen]byte)
}

// NileClientStatus is a thread-safe diagnostic snapshot of NileSyncClient.
type NileClientStatus struct {
	Running           bool
	Mode              string // "catching-up" | "following" | "disconnected"
	CurrentPeer       string
	PeerVersion       int32
	PeerCodeVersion   string
	PeerSolid         int64
	PeerHead          int64
	SyncedBlocks      int64 // net verified head growth across completed batches
	LiveBlocksApplied int64
	CompletedRounds   int
	PoolSize          int
	DiscoveredPeers   int
	LastError         string
}

// NileSyncClient connects to Nile java-tron peers using the native Varint32 +
// Snappy wire framing (nilewire) and drives NileInitialSync to fetch and apply
// canonical blocks serially into a local NileSyncBackend.
type NileSyncClient struct {
	cfg     NileClientConfig
	backend NileSyncBackend
	log     *slog.Logger

	mu         sync.Mutex
	started    bool
	cancel     context.CancelFunc
	activeConn net.Conn
	status     NileClientStatus
	done       chan struct{}
}

// NewNileSyncClient constructs a Nile P2P sync client with safe defaults.
func NewNileSyncClient(backend NileSyncBackend, cfg NileClientConfig, log *slog.Logger) *NileSyncClient {
	if log == nil {
		log = slog.Default()
	}
	cfg.Network = cfg.Network.withDefaults()
	if cfg.LocalIP == "" {
		cfg.LocalIP = "127.0.0.1"
	}
	if cfg.LocalPort == 0 {
		cfg.LocalPort = 18888
	}
	var zeroID [nilewire.HelloNodeIDSize]byte
	if cfg.LocalNodeID == zeroID {
		_, _ = rand.Read(cfg.LocalNodeID[:])
	}
	if cfg.BatchSize <= 0 {
		if cfg.Network.Name == "mainnet" {
			cfg.BatchSize = defaultMainnetBatchSize
		} else {
			cfg.BatchSize = defaultNileBatchSize
		}
	} else if cfg.BatchSize > nileFetchMaxBlocks {
		cfg.BatchSize = nileFetchMaxBlocks
	}
	if cfg.MaxHeight <= 0 {
		cfg.MaxHeight = defaultNileMaxHeight
	}
	if cfg.DialTimeout <= 0 {
		cfg.DialTimeout = defaultNileDialTimeout
	}
	if cfg.HandshakeTimeout <= 0 {
		cfg.HandshakeTimeout = defaultNileHandshakeTimeout
	}
	if cfg.IOTimeout <= 0 {
		cfg.IOTimeout = defaultNileIOTimeout
	}
	if cfg.FollowIdleTimeout <= 0 {
		cfg.FollowIdleTimeout = defaultNileFollowIdle
	}
	if cfg.RetryDelay <= 0 {
		cfg.RetryDelay = defaultNileRetryDelay
	}
	if cfg.DNSRefreshInterval <= 0 {
		cfg.DNSRefreshInterval = defaultDNSRefreshInterval
	}
	if cfg.Dial == nil {
		d := &net.Dialer{Timeout: cfg.DialTimeout}
		cfg.Dial = func(ctx context.Context, addr string) (net.Conn, error) {
			return d.DialContext(ctx, "tcp", addr)
		}
	}
	cfg.Peers = append([]string(nil), cfg.Peers...)
	cfg.DNSTrees = append([]string(nil), cfg.DNSTrees...)
	return &NileSyncClient{
		cfg:     cfg,
		backend: backend,
		log:     log,
	}
}

// Start launches the background Nile peer-rotation and block-sync loop.
func (c *NileSyncClient) Start(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.started {
		return errors.New("p2p: nile sync client already started")
	}
	if c.backend == nil {
		return errors.New("p2p: nile sync client requires a backend")
	}
	runCtx, cancel := context.WithCancel(ctx)
	c.started = true
	c.cancel = cancel
	c.done = make(chan struct{})
	c.status.Running = true
	go c.run(runCtx)
	return nil
}

// Stop cancels the sync loop, closes any active peer socket, and waits for exit.
func (c *NileSyncClient) Stop() error {
	c.mu.Lock()
	if !c.started {
		c.mu.Unlock()
		return nil
	}
	cancel := c.cancel
	conn := c.activeConn
	done := c.done
	c.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if conn != nil {
		_ = conn.Close()
	}
	<-done

	c.mu.Lock()
	c.started = false
	c.cancel = nil
	c.activeConn = nil
	c.status.Running = false
	c.status.CurrentPeer = ""
	c.mu.Unlock()
	return nil
}

// Wait blocks until the background sync loop exits (useful when MaxSyncRounds > 0).
func (c *NileSyncClient) Wait() {
	c.mu.Lock()
	done := c.done
	c.mu.Unlock()
	if done != nil {
		<-done
	}
}

// Status returns a snapshot of current sync progress and peer diagnostics.
func (c *NileSyncClient) Status() NileClientStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.status
}

func (c *NileSyncClient) setActiveConn(conn net.Conn) {
	c.mu.Lock()
	c.activeConn = conn
	c.mu.Unlock()
}

func (c *NileSyncClient) recordError(err error) {
	if err == nil {
		return
	}
	c.mu.Lock()
	c.status.LastError = err.Error()
	c.mu.Unlock()
}

func (c *NileSyncClient) run(ctx context.Context) {
	defer func() {
		c.mu.Lock()
		c.status.Running = false
		c.status.CurrentPeer = ""
		c.mu.Unlock()
		close(c.done)
	}()

	if len(c.cfg.Peers) == 0 && len(c.cfg.DNSTrees) == 0 {
		c.log.Warn("live-sync: no peers or DNS discovery trees configured; waiting for shutdown")
		<-ctx.Done()
		return
	}

	pool := make([]string, 0, len(c.cfg.Peers)+defaultDNSMaxPeersPerTree)
	inPool := make(map[string]struct{}, len(c.cfg.Peers)+defaultDNSMaxPeersPerTree)
	discoveredTotal := 0
	var lastDNSRefresh time.Time

	addToPool := func(addrs []string, prepend bool) int {
		added := make([]string, 0, len(addrs))
		for _, a := range addrs {
			if a == "" {
				continue
			}
			if _, ok := inPool[a]; ok {
				continue
			}
			inPool[a] = struct{}{}
			added = append(added, a)
		}
		if len(added) == 0 {
			return 0
		}
		if prepend {
			pool = append(added, pool...)
		} else {
			pool = append(pool, added...)
		}
		if len(pool) > maxDynamicPeerPoolSize {
			evicted := pool[maxDynamicPeerPoolSize:]
			for _, old := range evicted {
				delete(inPool, old)
			}
			pool = pool[:maxDynamicPeerPoolSize]
		}
		c.mu.Lock()
		c.status.PoolSize = len(pool)
		c.status.DiscoveredPeers = discoveredTotal
		c.mu.Unlock()
		return len(added)
	}

	refreshDNS := func(prepend bool) int {
		if len(c.cfg.DNSTrees) == 0 {
			return 0
		}
		lastDNSRefresh = time.Now()
		peers, err := discoverPeersFromTrees(ctx, c.cfg.DNSTrees, c.cfg.DNSResolver, defaultDNSMaxPeersPerTree, c.cfg.DNSAllowPrivateIPs)
		if err != nil {
			c.log.Warn("live-sync: DNS discovery failed", "trees", len(c.cfg.DNSTrees), "err", err)
			return 0
		}
		discoveredTotal += len(peers)
		n := addToPool(peers, prepend)
		if len(peers) > 0 {
			c.log.Info("live-sync: discovered peers via DNS tree", "found", len(peers), "added", n, "poolSize", len(pool))
		}
		return n
	}

	// Prefer DNS-discovered community fullnodes ahead of static seed nodes
	// (on TRON Mainnet, static seed nodes are almost always at max TCP slots).
	refreshDNS(false)
	addToPool(c.cfg.Peers, false)

	var connSeq uint64
	peerIdx := 0
	cooldownUntil := make(map[string]time.Time, len(pool))
	for ctx.Err() == nil {
		if c.reachedMaxRounds() {
			return
		}
		if len(c.cfg.DNSTrees) > 0 && (len(pool) == 0 || time.Since(lastDNSRefresh) >= c.cfg.DNSRefreshInterval) {
			if added := refreshDNS(true); added > 0 {
				peerIdx = 0
			}
		}
		if len(pool) == 0 {
			timer := time.NewTimer(c.cfg.RetryDelay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			continue
		}
		var addr string
		var earliest time.Time
		now := time.Now()
		for range len(pool) {
			candidate := pool[peerIdx%len(pool)]
			peerIdx++
			if until := cooldownUntil[candidate]; now.Before(until) {
				if earliest.IsZero() || until.Before(earliest) {
					earliest = until
				}
				continue
			}
			addr = candidate
			break
		}
		if addr == "" {
			// All known peers are cooling down; try discovering fresh peers before sleeping.
			if len(c.cfg.DNSTrees) > 0 && time.Since(lastDNSRefresh) >= max(c.cfg.RetryDelay*5, 10*time.Second) {
				if added := refreshDNS(true); added > 0 {
					peerIdx = 0
					continue
				}
			}
			wait := time.Until(earliest)
			if wait <= 0 {
				wait = c.cfg.RetryDelay
			}
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			continue
		}
		connSeq++

		roundsBefore := c.Status().CompletedRounds
		err := c.syncWithPeer(ctx, addr, connSeq)
		if err == nil || c.reachedMaxRounds() || ctx.Err() != nil {
			return
		}
		c.recordError(err)
		if c.Status().CompletedRounds > roundsBefore {
			delete(cooldownUntil, addr)
			// Promote proven-productive peers toward the front of the pool so
			// transient disconnects reconnect quickly instead of scanning dead IPs.
			for i, p := range pool {
				if p == addr {
					if i > 0 {
						copy(pool[1:i+1], pool[0:i])
						pool[0] = addr
					}
					break
				}
			}
		} else {
			var refused *nilewire.HelloRefusedError
			var admitErr *NileAdmissionError
			switch {
			case errors.As(err, &refused):
				switch refused.Code {
				case nilewire.HelloTimeBanned:
					backoff := max(c.cfg.RetryDelay*20, 45*time.Second)
					if c.cfg.RetryDelay < time.Second {
						backoff = c.cfg.RetryDelay
					}
					cooldownUntil[addr] = time.Now().Add(backoff)
				case nilewire.HelloTooManyPeers, nilewire.HelloTooManyWithSameIP:
					backoff := max(c.cfg.RetryDelay*10, 20*time.Second)
					if c.cfg.RetryDelay < time.Second {
						backoff = c.cfg.RetryDelay
					}
					cooldownUntil[addr] = time.Now().Add(backoff)
				}
			case errors.Is(err, errNileFollowStalled) || (errors.As(err, &admitErr) && (admitErr.Reason == NileMissingHistory || admitErr.Reason == NilePeerCannotBridge)):
				// Stalled observer/echo peers or far-behind peers are demoted
				// aggressively so rotation reaches live synced fullnodes quickly.
				backoff := max(c.cfg.RetryDelay*300, 10*time.Minute)
				if c.cfg.RetryDelay < time.Second {
					backoff = c.cfg.RetryDelay
				}
				cooldownUntil[addr] = time.Now().Add(backoff)
			case len(pool) > 1:
				backoff := max(c.cfg.RetryDelay*5, 15*time.Second)
				if c.cfg.RetryDelay < time.Second {
					backoff = c.cfg.RetryDelay
				}
				cooldownUntil[addr] = time.Now().Add(backoff)
			}
		}
		c.log.Info("live-sync: peer session ended, rotating", "peer", addr, "err", err)

		// Rotate immediately across remaining peers before sleeping RetryDelay
		// at the end of a full pass.
		if len(pool) > 0 && peerIdx%len(pool) == 0 {
			timer := time.NewTimer(c.cfg.RetryDelay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}
}

func (c *NileSyncClient) reachedMaxRounds() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cfg.MaxSyncRounds > 0 && c.status.CompletedRounds >= c.cfg.MaxSyncRounds {
		return true
	}
	if c.cfg.MaxLiveBlocks > 0 && c.status.LiveBlocksApplied >= int64(c.cfg.MaxLiveBlocks) {
		return true
	}
	return false
}

func (c *NileSyncClient) syncWithPeer(ctx context.Context, addr string, connSeq uint64) error {
	dialCtx, dialCancel := context.WithTimeout(ctx, c.cfg.DialTimeout)
	conn, err := c.cfg.Dial(dialCtx, addr)
	dialCancel()
	if err != nil {
		return fmt.Errorf("dial %s: %w", addr, err)
	}
	c.setActiveConn(conn)

	// Unblock any active I/O promptly when ctx is canceled.
	closed := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-closed:
		}
	}()
	defer func() {
		close(closed)
		_ = conn.Close()
		c.setActiveConn(nil)
		c.mu.Lock()
		c.status.CurrentPeer = ""
		c.status.Mode = "disconnected"
		c.mu.Unlock()
	}()

	nowMS := time.Now().UnixMilli()
	localHello := nilewire.TransportHello{
		From: nilewire.HelloEndpoint{
			IPv4:   c.cfg.LocalIP,
			Port:   c.cfg.LocalPort,
			NodeID: c.cfg.LocalNodeID,
		},
		NetworkID: c.cfg.Network.P2PVersion,
		Code:      nilewire.HelloNormal,
		Timestamp: nowMS,
		Version:   1,
	}

	admit := func(peer nilewire.TransportHello) (bool, error) {
		if peer.From.NodeID == c.cfg.LocalNodeID {
			return false, errors.New("peer echoed local node ID")
		}
		return true, nil
	}
	wire, err := nilewire.NewOutboundTransportWithDeadline(conn, localHello, admit, time.Now().Add(c.cfg.HandshakeTimeout))
	if err != nil {
		return fmt.Errorf("init transport: %w", err)
	}
	peerTransport, err := wire.ExchangeHello()
	if err != nil {
		return fmt.Errorf("transport HELLO: %w", err)
	}

	// Send application P2P_HELLO (0x20) from our current local chain snapshot.
	initial := NewInitialSyncForNetwork(nil, c.cfg.Network)
	source := NileSyncSource{Peer: addr, Connection: connSeq}
	policy := NileSyncPolicy{MaxHeight: c.cfg.MaxHeight, Timeout: c.cfg.IOTimeout * 2}
	ep := NileHelloEndpoint{
		IPv4:   c.cfg.LocalIP,
		Port:   int(c.cfg.LocalPort),
		NodeID: c.cfg.LocalNodeID[:],
	}
	if err := initial.PrepareLocalHello(source, c.backend, ep, nowMS, policy); err != nil {
		return fmt.Errorf("prepare local P2P_HELLO: %w", err)
	}
	localAppHello, err := initial.TakeLocalHello(source)
	if err != nil {
		return fmt.Errorf("take local P2P_HELLO: %w", err)
	}
	if err := wire.WriteUpperPayloadUntil(localAppHello.Message, time.Now().Add(c.cfg.IOTimeout)); err != nil {
		return fmt.Errorf("write local P2P_HELLO: %w", err)
	}

	// Receive peer P2P_HELLO (0x20), answering Pings and skipping unsolicited
	// broadcast frames (e.g. 0x34 PBFT_COMMIT_MSG).
	appHelloBytes, err := c.readUpperTag(ctx, wire, nileHelloMessage)
	if err != nil {
		return fmt.Errorf("read peer P2P_HELLO: %w", err)
	}
	if err := checkLivePeerHelloIdentity(appHelloBytes, peerTransport.From.NodeID); err != nil {
		return fmt.Errorf("peer P2P_HELLO identity: %w", err)
	}
	var decodedHello core.HelloMessage
	if err := proto.Unmarshal(appHelloBytes[1:], &decodedHello); err != nil {
		return fmt.Errorf("decode peer P2P_HELLO: %w", err)
	}

	c.mu.Lock()
	c.status.Mode = "catching-up"
	c.status.CurrentPeer = addr
	c.status.PeerVersion = peerTransport.Version
	c.status.PeerCodeVersion = string(decodedHello.CodeVersion)
	c.status.PeerSolid = decodedHello.GetSolidBlockId().GetNumber()
	c.status.PeerHead = decodedHello.GetHeadBlockId().GetNumber()
	c.mu.Unlock()
	c.log.Info("nile-sync: connected to peer",
		"peer", addr,
		"wireVersion", peerTransport.Version,
		"codeVersion", string(decodedHello.CodeVersion),
		"peerSolid", decodedHello.GetSolidBlockId().GetNumber(),
		"peerHead", decodedHello.GetHeadBlockId().GetNumber(),
		"peerLowest", decodedHello.LowestBlockNum,
	)

	// Round 1 uses the already-prepared paired exchange; subsequent rounds reuse
	// the same persistent TCP connection with a fresh NileInitialSync instance
	// pinned to the newly advanced local chain revision.
	var progress *NileChainSnapshot
	roundSync := initial
	roundSource := source
	for round := 0; ctx.Err() == nil; round++ {
		if c.reachedMaxRounds() {
			return nil
		}
		var summary *NileSummaryRequest
		if round == 0 {
			summary, err = roundSync.ReceivePeerHello(roundSource, appHelloBytes)
		} else {
			roundSync = NewInitialSyncForNetwork(nil, c.cfg.Network)
			roundSource = NileSyncSource{Peer: addr, Connection: uint64(round + 1)}
			summary, err = roundSync.Begin(roundSource, appHelloBytes, c.backend, policy)
		}
		if err != nil {
			var admitErr *NileAdmissionError
			if errors.As(err, &admitErr) && admitErr.Reason == NilePeerNotAhead {
				peer, err := InspectPeerHello(appHelloBytes, c.cfg.Network)
				if err != nil {
					return err
				}
				snap, err := c.liveAnchor(*peer, progress)
				if err != nil {
					return err
				}
				return c.followLiveHead(ctx, wire, addr, snap)
			}
			return fmt.Errorf("build SYNC_BLOCK_CHAIN: %w", err)
		}

		if err := wire.WriteUpperPayloadUntil(summary.Message, time.Now().Add(c.cfg.IOTimeout)); err != nil {
			return fmt.Errorf("write SYNC_BLOCK_CHAIN: %w", err)
		}
		invBytes, err := c.readUpperTag(ctx, wire, nileBlockChainInventory)
		if err != nil {
			return fmt.Errorf("read BLOCK_CHAIN_INVENTORY: %w", err)
		}
		if err := roundSync.ReceiveInventory(roundSource, invBytes); err != nil {
			return fmt.Errorf("validate BLOCK_CHAIN_INVENTORY: %w", err)
		}
		plan, err := roundSync.TakePlan(roundSource)
		if err != nil {
			return fmt.Errorf("take inventory plan: %w", err)
		}
		if len(plan.IDs) == 0 {
			continue
		}

		// Drain the entire validated inventory in batches of BatchSize on this
		// persistent connection before sending another SYNC_BLOCK_CHAIN.
		snap, err := c.backend.Snapshot()
		if err != nil {
			return err
		}
		if snap.Revision != plan.ViewRevision {
			return ErrNileViewStale
		}
		anchor := plan.Anchor
		for offset := 0; offset < len(plan.IDs) && ctx.Err() == nil; {
			if c.reachedMaxRounds() {
				return nil
			}
			// A fork needs enough children to overtake the old head before
			// it can be verified. Bound the overlap to one fetch window.
			need := snap.Head.Number - anchor.Number + 1
			if need <= 0 || need > nileFetchMaxBlocks {
				return fmt.Errorf("Nile fork exceeds fetch window")
			}
			end := min(offset+max(c.cfg.BatchSize, int(need)), len(plan.IDs))
			after, err := c.fetchAndApplySlice(ctx, wire, plan.IDs[offset:end], snap, anchor)
			if err != nil {
				return err
			}
			applied := int(after.Head.Number - snap.Head.Number)
			lastNum, lastID := after.Head.Number, after.Head.ID
			progress = &after
			snap, anchor, offset = after, after.Head, end

			c.mu.Lock()
			c.status.SyncedBlocks += int64(applied)
			c.status.CompletedRounds++
			c.mu.Unlock()
			c.log.Info("nile-sync: applied block batch",
				"peer", addr,
				"applied", applied,
				"headNum", lastNum,
				"headID", fmt.Sprintf("%x", lastID[:8]),
				"remaining", plan.Remaining+int64(len(plan.IDs)-offset),
			)
			if c.cfg.OnBatch != nil {
				c.cfg.OnBatch(addr, applied, lastNum, lastID)
			}
		}
	}
	return ctx.Err()
}

func (c *NileSyncClient) fetchAndApplySlice(ctx context.Context, wire *nilewire.OutboundTransport, slice []PeerBlock, snap NileChainSnapshot, anchor NileChainPoint) (NileChainSnapshot, error) {
	var empty NileChainSnapshot
	if len(slice) == 0 || len(slice) > nileFetchMaxBlocks {
		return empty, fmt.Errorf("invalid Nile fetch length %d", len(slice))
	}
	var blocks []*core.Block
	for len(slice) > 0 {
		if err := c.backend.CheckRevision(snap.Revision); err != nil {
			return empty, err
		}
		n := min(len(slice), c.cfg.BatchSize)
		part, err := c.fetchNileBlocks(ctx, wire, slice[:n])
		if err != nil {
			return empty, err
		}
		blocks = append(blocks, part...)
		slice = slice[n:]
	}
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	return c.applyNileBatch(snap, anchor, blocks)
}

func (c *NileSyncClient) fetchNileBlocks(ctx context.Context, wire *nilewire.OutboundTransport, slice []PeerBlock) ([]*core.Block, error) {
	inv := &core.Inventory{Type: core.Inventory_BLOCK, Ids: make([][]byte, 0, len(slice))}
	wantSlot := make(map[[block.HashLen]byte]int, len(slice))
	for i, item := range slice {
		raw, err := hex.DecodeString(item.ID)
		if err != nil || len(raw) != block.HashLen {
			return nil, fmt.Errorf("invalid planned block ID %q", item.ID)
		}
		id := [block.HashLen]byte(raw)
		if _, dup := wantSlot[id]; dup || !localIDAtFor(id, item.Number, c.cfg.Network.GenesisID) {
			return nil, fmt.Errorf("invalid or duplicate planned ID at #%d", item.Number)
		}
		wantSlot[id] = i
		inv.Ids = append(inv.Ids, raw)
	}
	reqBody, err := proto.Marshal(inv)
	if err != nil {
		return nil, fmt.Errorf("marshal FETCH_INV_DATA: %w", err)
	}
	if err := wire.WriteUpperPayloadUntil(append([]byte{nileFetchInvData}, reqBody...), time.Now().Add(c.cfg.IOTimeout)); err != nil {
		return nil, fmt.Errorf("write FETCH_INV_DATA: %w", err)
	}

	receivedBlocks := make([]*core.Block, len(slice))
	receivedCount := 0
	for receivedCount < len(slice) {
		msg, err := c.readUpperTag(ctx, wire, nileBlockMessage)
		if err != nil {
			return nil, fmt.Errorf("read BLOCK (%d/%d): %w", receivedCount, len(slice), err)
		}
		if len(msg) < 2 || len(msg) > nileFetchMaxBlockBytes {
			return nil, fmt.Errorf("block frame size %d out of bounds", len(msg))
		}
		var blk core.Block
		if err := proto.Unmarshal(msg[1:], &blk); err != nil {
			return nil, fmt.Errorf("unmarshal BLOCK: %w", err)
		}
		rawID, err := block.ID(&blk)
		if err != nil || len(rawID) != block.HashLen {
			return nil, fmt.Errorf("compute BLOCK ID: %w", err)
		}
		id := [block.HashLen]byte(rawID)
		slot, ok := wantSlot[id]
		if !ok {
			// Skip unsolicited live head broadcasts that weren't part of this fetch slice.
			continue
		}
		if receivedBlocks[slot] != nil {
			continue // duplicate delivery
		}
		if block.Number(&blk) != slice[slot].Number {
			return nil, fmt.Errorf("block height mismatch: got %d want %d", block.Number(&blk), slice[slot].Number)
		}
		root, err := block.CalcTxTrieRoot(blk.GetTransactions())
		if err != nil || !bytes.Equal(root, blk.GetBlockHeader().GetRawData().GetTxTrieRoot()) {
			return nil, fmt.Errorf("block %d txTrieRoot mismatch", slice[slot].Number)
		}
		if err := txidentity.CheckUnique(blk.GetTransactions()); err != nil {
			return nil, fmt.Errorf("block %d duplicate transaction identity: %w", slice[slot].Number, err)
		}
		receivedBlocks[slot] = &blk
		receivedCount++
	}
	return receivedBlocks, nil
}

// readUpperTag reads post-handshake frames until one with upper tag wantTag
// arrives. Transport Pings are answered immediately with Pong, and unsolicited
// broadcast frames (e.g. 0x34 PBFT_COMMIT_MSG, 0x05 INVENTORY, 0x06 TRX) are
// skipped up to maxSkippedBroadcastFrames.
func (c *NileSyncClient) readUpperTag(ctx context.Context, wire *nilewire.OutboundTransport, wantTag byte) ([]byte, error) {
	deadline := time.Now().Add(c.cfg.IOTimeout)
	for skipped := 0; skipped < maxSkippedBroadcastFrames; skipped++ {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		msg, err := wire.ReadValidatedClassifiedUntil(deadline)
		if err != nil {
			return nil, err
		}
		if msg.KeepAlive != nil {
			if msg.KeepAlive.Kind == nilewire.TransportPing {
				if err := wire.WritePongUntil(time.Now().Add(5 * time.Second)); err != nil {
					return nil, fmt.Errorf("reply transport PONG: %w", err)
				}
			}
			continue
		}
		if len(msg.UpperPayload) == 0 {
			continue
		}
		if msg.UpperPayload[0] == wantTag {
			return msg.UpperPayload, nil
		}
	}
	return nil, fmt.Errorf("exceeded %d interleaved frames waiting for tag 0x%02x", maxSkippedBroadcastFrames, wantTag)
}

var (
	errNileGapDetected   = errors.New("live announcement ahead of local head; need catch-up sync")
	errNileFollowStalled = errors.New("follow live head: no new block received within idle timeout")
)

// checkLivePeerHelloIdentity verifies transport-to-application NodeID binding
// and endpoint validity for outbound live sync peers, while tolerating signed
// SR/FullNode P2P_HELLO fields (address/signature) that mainnet nodes advertise.
func checkLivePeerHelloIdentity(message []byte, want [nilewire.HelloNodeIDSize]byte) error {
	if len(message) < 2 || len(message) > NileHelloLimit || message[0] != 0x20 {
		return ErrNileStaticPeerHelloFrame
	}
	var hello core.HelloMessage
	if err := (proto.UnmarshalOptions{RecursionLimit: 16}).Unmarshal(message[1:], &hello); err != nil {
		return fmt.Errorf("%w: malformed protobuf body", ErrNileStaticPeerHelloFrame)
	}
	from := hello.GetFrom()
	if from == nil || len(from.GetNodeId()) != len(want) || want == ([nilewire.HelloNodeIDSize]byte{}) {
		return fmt.Errorf("%w: a complete From.NodeId is required for peer binding", ErrNileStaticPeerHelloUnsupported)
	}
	if !bytes.Equal(from.GetNodeId(), want[:]) {
		return ErrNileStaticPeerHelloIdentity
	}
	if _, err := makeNileHelloEndpoint(NileHelloEndpoint{
		IPv4: string(from.GetAddress()), IPv6: string(from.GetAddressIpv6()),
		Port: int(from.GetPort()), NodeID: from.GetNodeId(),
	}); err != nil {
		return fmt.Errorf("%w: invalid application From endpoint", ErrNileStaticPeerHelloUnsupported)
	}
	return nil
}

// sendHeadSyncConfirm sends a compact SYNC_BLOCK_CHAIN (0x08) carrying our
// current solid+head locator. java-tron SyncBlockChainMsgHandler only flips
// peer.setNeedSyncFromUs(false) — enabling live 0x06 INVENTORY broadcasts —
// once it receives a SYNC_BLOCK_CHAIN whose lost-block response has size == 1.
func (c *NileSyncClient) sendHeadSyncConfirm(wire *nilewire.OutboundTransport, snap NileChainSnapshot) error {
	if err := c.backend.CheckRevision(snap.Revision); err != nil {
		return err
	}
	inv := &core.BlockInventory{Type: core.BlockInventory_SYNC}
	if snap.Solid.Number > 0 && snap.Solid.Number < snap.Head.Number {
		inv.Ids = append(inv.Ids, &core.BlockInventory_BlockId{
			Hash:   snap.Solid.ID[:],
			Number: snap.Solid.Number,
		})
	}
	inv.Ids = append(inv.Ids, &core.BlockInventory_BlockId{
		Hash:   snap.Head.ID[:],
		Number: snap.Head.Number,
	})
	payload, err := proto.Marshal(inv)
	if err != nil {
		return fmt.Errorf("marshal sync confirm: %w", err)
	}
	return wire.WriteUpperPayloadUntil(append([]byte{nileSyncBlockChain}, payload...), time.Now().Add(c.cfg.IOTimeout))
}

// followLiveHead stays connected after catching up to the peer's advertised
// head, subscribing to live 0x06 INVENTORY block announcements (fetching via
// 0x07 FETCH_INV_DATA) and direct 0x02 BLOCK pushes while answering Pings.
func (c *NileSyncClient) followLiveHead(ctx context.Context, wire *nilewire.OutboundTransport, addr string, initial NileChainSnapshot) error {
	if err := c.sendHeadSyncConfirm(wire, initial); err != nil {
		return fmt.Errorf("follow live head sync confirm: %w", err)
	}
	c.mu.Lock()
	c.status.Mode = "following"
	c.mu.Unlock()
	c.log.Info("nile-sync: caught up, following live announcements", "peer", addr)

	followTimeout := max(c.cfg.IOTimeout, 30*time.Second)
	lastBlockAt := time.Now()
	for ctx.Err() == nil {
		if c.reachedMaxRounds() {
			return nil
		}
		idleDeadline := lastBlockAt.Add(c.cfg.FollowIdleTimeout)
		if !time.Now().Before(idleDeadline) {
			return errNileFollowStalled
		}
		readDeadline := time.Now().Add(followTimeout)
		if idleDeadline.Before(readDeadline) {
			readDeadline = idleDeadline
		}
		msg, err := wire.ReadValidatedClassifiedUntil(readDeadline)
		if err != nil {
			if !time.Now().Before(idleDeadline) {
				return errNileFollowStalled
			}
			return fmt.Errorf("follow live head: %w", err)
		}
		if msg.KeepAlive != nil {
			if msg.KeepAlive.Kind == nilewire.TransportPing {
				if err := wire.WritePongUntil(time.Now().Add(5 * time.Second)); err != nil {
					return fmt.Errorf("follow live head reply PONG: %w", err)
				}
			}
			continue
		}
		body := msg.UpperPayload
		if len(body) < 2 {
			continue
		}
		switch body[0] {
		case nileBlockChainInventory:
			var inv core.ChainInventory
			if err := (proto.UnmarshalOptions{RecursionLimit: 16}).Unmarshal(body[1:], &inv); err != nil {
				continue
			}
			snap, err := c.backend.Snapshot()
			if err != nil {
				return fmt.Errorf("snapshot on live inventory: %w", err)
			}
			if len(inv.Ids) == 0 || len(inv.Ids) > nileSyncBatch+1 {
				return fmt.Errorf("invalid live inventory length %d", len(inv.Ids))
			}
			first, ok := inventoryPointFor(inv.Ids[0], c.cfg.Network.GenesisID)
			if !ok || first.Number > snap.Head.Number {
				return errNileGapDetected
			}
			var slice []PeerBlock
			for i, item := range inv.Ids {
				p, ok := inventoryPointFor(item, c.cfg.Network.GenesisID)
				if !ok || p.Number != first.Number+int64(i) || p.Number > c.cfg.MaxHeight {
					return errNileGapDetected
				}
				if p.Number <= snap.Head.Number {
					if err := requirePointFor(c.backend, snap.Revision, p, c.cfg.Network.GenesisID); err != nil {
						return err
					}
					continue
				}
				slice = append(slice, PeerBlock{Number: p.Number, ID: hex.EncodeToString(p.ID[:])})
			}
			if len(slice) == 0 {
				continue
			}
			for len(slice) > 0 {
				n := min(len(slice), c.cfg.BatchSize)
				after, err := c.fetchAndApplySlice(ctx, wire, slice[:n], snap, snap.Head)
				if err != nil {
					return fmt.Errorf("fetch trailing blocks: %w", err)
				}
				c.recordLiveBlock(addr, n, after.Head.Number, after.Head.ID)
				lastBlockAt = time.Now()
				snap, slice = after, slice[n:]
				if c.reachedMaxRounds() {
					return nil
				}
			}
			if err := c.sendHeadSyncConfirm(wire, snap); err != nil {
				return fmt.Errorf("follow live head re-confirm: %w", err)
			}
		case nileBlockAnnouncement:
			points, err := decodeNileAnnouncement(body, c.cfg.MaxHeight)
			if err != nil {
				// Ignore TRX inventory (NileSyncNoRequest) or noisy packets.
				continue
			}
			snap, err := c.backend.Snapshot()
			if err != nil {
				return fmt.Errorf("snapshot while following: %w", err)
			}
			for _, pt := range points {
				if pt.Number <= snap.Head.Number {
					if pt.Number == snap.Head.Number && pt.ID != snap.Head.ID {
						return errNileGapDetected
					}
					continue
				}
				if pt.Number > snap.Head.Number+1 {
					return fmt.Errorf("%w: announced #%d while local head is #%d", errNileGapDetected, pt.Number, snap.Head.Number)
				}
				after, err := c.fetchAndApplySlice(ctx, wire, []PeerBlock{{
					Number: pt.Number,
					ID:     hex.EncodeToString(pt.ID[:]),
				}}, snap, snap.Head)
				if err != nil {
					return fmt.Errorf("fetch announced block #%d: %w", pt.Number, err)
				}
				c.recordLiveBlock(addr, 1, after.Head.Number, after.Head.ID)
				lastBlockAt = time.Now()
				snap = after
				if c.reachedMaxRounds() {
					return nil
				}
			}
		case nileBlockMessage:
			if len(body) > nileFetchMaxBlockBytes {
				continue
			}
			var blk core.Block
			if err := proto.Unmarshal(body[1:], &blk); err != nil {
				continue
			}
			snap, err := c.backend.Snapshot()
			if err != nil {
				return fmt.Errorf("snapshot on live block: %w", err)
			}
			num := block.Number(&blk)
			if num < snap.Head.Number {
				continue
			}
			if num > snap.Head.Number+1 {
				return fmt.Errorf("%w: pushed #%d while local head is #%d", errNileGapDetected, num, snap.Head.Number)
			}
			if num == snap.Head.Number {
				id, err := block.ID(&blk)
				if err != nil || !bytes.Equal(id, snap.Head.ID[:]) {
					return errNileGapDetected
				}
				continue
			}
			root, err := block.CalcTxTrieRoot(blk.GetTransactions())
			if err != nil || !bytes.Equal(root, blk.GetBlockHeader().GetRawData().GetTxTrieRoot()) {
				return fmt.Errorf("live block #%d txTrieRoot mismatch", num)
			}
			if err := txidentity.CheckUnique(blk.GetTransactions()); err != nil {
				return fmt.Errorf("live block #%d duplicate tx identity: %w", num, err)
			}
			after, err := c.applyNileBatch(snap, snap.Head, []*core.Block{&blk})
			if err != nil {
				return fmt.Errorf("apply live block #%d: %w", num, err)
			}
			c.recordLiveBlock(addr, 1, after.Head.Number, after.Head.ID)
			lastBlockAt = time.Now()
		}
	}
	return ctx.Err()
}

func (c *NileSyncClient) recordLiveBlock(addr string, applied int, headNum int64, headID [block.HashLen]byte) {
	c.mu.Lock()
	c.status.SyncedBlocks += int64(applied)
	c.status.LiveBlocksApplied += int64(applied)
	c.status.CompletedRounds++
	if headNum > c.status.PeerHead {
		c.status.PeerHead = headNum
	}
	c.mu.Unlock()
	c.log.Info("nile-sync: applied live announced block",
		"peer", addr,
		"headNum", headNum,
		"headID", fmt.Sprintf("%x", headID[:8]),
	)
	if c.cfg.OnBatch != nil {
		c.cfg.OnBatch(addr, applied, headNum, headID)
	}
}
