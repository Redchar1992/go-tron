package p2p

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	"github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"
	"google.golang.org/protobuf/encoding/protowire"

	"github.com/Redchar1992/go-tron/internal/block"
	gotroncrypto "github.com/Redchar1992/go-tron/internal/crypto"
	core "github.com/Redchar1992/go-tron/internal/proto/core"
)

type mapTXTResolver map[string][]string

func (m mapTXTResolver) LookupTXT(_ context.Context, name string) ([]string, error) {
	recs, ok := m[name]
	if !ok {
		return nil, fmt.Errorf("NXDOMAIN %s", name)
	}
	return recs, nil
}

func buildSignedDNSTreeFixture(t *testing.T, domain string, priv *secp256k1.PrivateKey, nodes []struct {
	ip   string
	port uint64
}) (string, mapTXTResolver) {
	t.Helper()
	// Encode CompressNodes leaf.
	var leafProto []byte
	for _, n := range nodes {
		var entry []byte
		entry = protowire.AppendTag(entry, 1, protowire.BytesType)
		entry = protowire.AppendString(entry, n.ip)
		entry = protowire.AppendTag(entry, 2, protowire.VarintType)
		entry = protowire.AppendVarint(entry, n.port)
		leafProto = protowire.AppendTag(leafProto, 1, protowire.BytesType)
		leafProto = protowire.AppendBytes(leafProto, entry)
	}
	leafTXT := dnsNodesPrefix + base64.RawURLEncoding.EncodeToString(leafProto)
	leafHash := dnsEntryHash(leafTXT)

	branchTXT := dnsBranchPrefix + leafHash
	branchHash := dnsEntryHash(branchTXT)

	var rootContent []byte
	rootContent = protowire.AppendTag(rootContent, 1, protowire.BytesType)
	rootContent = protowire.AppendString(rootContent, branchHash)
	rootContent = protowire.AppendTag(rootContent, 2, protowire.BytesType)
	rootContent = protowire.AppendString(rootContent, "")
	rootContent = protowire.AppendTag(rootContent, 3, protowire.VarintType)
	rootContent = protowire.AppendVarint(rootContent, 42)

	rootObj := &dnsTreeRoot{NodeRoot: branchHash, Seq: 42}
	compact := ecdsa.SignCompact(priv, gotroncrypto.Keccak256([]byte(rootObj.signedText())), false)
	var sig [65]byte
	copy(sig[0:64], compact[1:65])
	sig[64] = compact[0]
	sigB64 := base64.RawURLEncoding.EncodeToString(sig[:])

	var rootProto []byte
	rootProto = protowire.AppendTag(rootProto, 1, protowire.BytesType)
	rootProto = protowire.AppendBytes(rootProto, rootContent)
	rootProto = protowire.AppendTag(rootProto, 2, protowire.BytesType)
	rootProto = protowire.AppendString(rootProto, sigB64)
	rootTXT := dnsRootPrefix + base64.RawURLEncoding.EncodeToString(rootProto)

	pubB32 := dnsBase32NoPad.EncodeToString(priv.PubKey().SerializeCompressed())
	url := fmt.Sprintf("tree://%s@%s", pubB32, domain)

	resolver := mapTXTResolver{
		domain:                       {rootTXT},
		branchHash + "." + domain:    {branchTXT},
		leafHash + "." + domain:      {leafTXT},
	}
	return url, resolver
}

func TestParseDNSTreeURLOfficialMainnet(t *testing.T) {
	u, err := ParseDNSTreeURL("tree://AKMQMNAJJBL73LXWPXDI4I5ZWWIZ4AWO34DWQ636QOBBXNFXH3LQS@main.trondisco.net")
	if err != nil {
		t.Fatalf("ParseDNSTreeURL official mainnet: %v", err)
	}
	if u.Domain != "main.trondisco.net" || len(u.PubKey.SerializeCompressed()) != 33 {
		t.Fatalf("unexpected parsed URL: %+v", u)
	}
	if _, err := ParseDNSTreeURL("https://main.trondisco.net"); err == nil {
		t.Fatal("expected error for non-tree scheme")
	}
}

func TestDiscoverDNSTreePeersOfflineSignedAndTamperRejection(t *testing.T) {
	priv, err := secp256k1.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	url, resolver := buildSignedDNSTreeFixture(t, "test.trondisco.local", priv, []struct {
		ip   string
		port uint64
	}{
		{"2.31.187.42", 18895},
		{"3.87.184.233", 18888},
		{"127.0.0.1", 18888},  // filtered out when AllowPrivateIPs=false
		{"10.0.0.5", 18888},   // filtered out when AllowPrivateIPs=false
		{"2.31.187.42", 18895}, // duplicate
	})

	res, err := DiscoverDNSTreePeers(context.Background(), url, DNSDiscoveryOptions{
		Resolver:       resolver,
		DisableShuffle: true,
	})
	if err != nil {
		t.Fatalf("DiscoverDNSTreePeers: %v", err)
	}
	if res.Seq != 42 || len(res.Peers) != 2 || res.Peers[0] != "2.31.187.42:18895" || res.Peers[1] != "3.87.184.233:18888" {
		t.Fatalf("unexpected discovery result: %+v", res)
	}

	// Wrong pinned public key must fail signature verification.
	otherPriv, _ := secp256k1.GeneratePrivateKey()
	wrongURL := fmt.Sprintf("tree://%s@test.trondisco.local", dnsBase32NoPad.EncodeToString(otherPriv.PubKey().SerializeCompressed()))
	if _, err := DiscoverDNSTreePeers(context.Background(), wrongURL, DNSDiscoveryOptions{Resolver: resolver}); err == nil {
		t.Fatal("expected root signature mismatch error for wrong pubkey")
	}

	// Tampered leaf content (hash mismatch against subdomain label) must be rejected.
	for k, v := range resolver {
		if k != "test.trondisco.local" && len(v) > 0 && v[0][:len(dnsNodesPrefix)] == dnsNodesPrefix {
			resolver[k] = []string{v[0] + "A"}
		}
	}
	resTampered, err := DiscoverDNSTreePeers(context.Background(), url, DNSDiscoveryOptions{
		Resolver:       resolver,
		DisableShuffle: true,
	})
	if err != nil {
		t.Fatalf("unexpected error on tampered leaf: %v", err)
	}
	if len(resTampered.Peers) != 0 {
		t.Fatalf("tampered leaf must yield 0 peers, got %v", resTampered.Peers)
	}
}

func TestDiscoverDNSTreePeersLiveMainnet(t *testing.T) {
	if os.Getenv("GOTRON_MAINNET_PROBE") != "1" {
		t.Skip("set GOTRON_MAINNET_PROBE=1 to query live main.trondisco.net")
	}
	const officialMainnetTree = "tree://AKMQMNAJJBL73LXWPXDI4I5ZWWIZ4AWO34DWQ636QOBBXNFXH3LQS@main.trondisco.net"
	res, err := DiscoverDNSTreePeers(context.Background(), officialMainnetTree, DNSDiscoveryOptions{
		MaxNodes:   16,
		MaxQueries: 32,
	})
	if err != nil {
		t.Fatalf("DiscoverDNSTreePeers(live main.trondisco.net): %v", err)
	}
	if len(res.Peers) == 0 {
		t.Fatalf("expected live Mainnet peers from main.trondisco.net, got 0 (seq=%d queries=%d)", res.Seq, res.Queries)
	}
	t.Logf("LIVE DNS TREE VERIFIED! domain=%s seq=%d queries=%d peers(%d)=%v",
		res.Domain, res.Seq, res.Queries, len(res.Peers), res.Peers)
}

type stubSyncBackend struct{}

func (stubSyncBackend) Snapshot() (NileChainSnapshot, error) {
	return NileChainSnapshot{}, errors.New("unused")
}
func (stubSyncBackend) CanonicalID(uint64, int64) ([block.HashLen]byte, bool, error) {
	return [block.HashLen]byte{}, false, errors.New("unused")
}
func (stubSyncBackend) CheckRevision(uint64) error                  { return nil }
func (stubSyncBackend) HasRetainedBlocks(uint64, int64, int64) (bool, error) { return false, nil }
func (stubSyncBackend) PushBlock(*core.Block) error                 { return nil }

func TestNileSyncClientBootstrapsFromDNSTree(t *testing.T) {
	priv, err := secp256k1.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	url, resolver := buildSignedDNSTreeFixture(t, "sync.trondisco.local", priv, []struct {
		ip   string
		port uint64
	}{
		{"198.51.100.10", 18888},
		{"198.51.100.11", 18888},
		{"198.51.100.11", 18889},
		{"198.51.100.11", 18890}, // capped at MaxPerIP=2
	})

	var mu sync.Mutex
	dialed := make(map[string]int)
	gotFirst := make(chan struct{}, 1)

	client := NewNileSyncClient(stubSyncBackend{}, NileClientConfig{
		Network:     MainnetSyncNetwork(),
		DNSTrees:    []string{url},
		DNSResolver: resolver,
		RetryDelay:  5 * time.Millisecond,
		DialTimeout: 50 * time.Millisecond,
		Dial: func(_ context.Context, addr string) (net.Conn, error) {
			mu.Lock()
			dialed[addr]++
			count := len(dialed)
			mu.Unlock()
			if count >= 2 {
				select {
				case gotFirst <- struct{}{}:
				default:
				}
			}
			return nil, errors.New("synthetic dial failure")
		},
	}, nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := client.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	select {
	case <-gotFirst:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for NileSyncClient to dial DNS-discovered peers")
	}
	st := client.Status()
	cancel()
	if err := client.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	if st.DiscoveredPeers < 3 || st.PoolSize != 3 {
		t.Fatalf("unexpected DNS pool status: discovered=%d poolSize=%d (want >=3, 3 with MaxPerIP=2)", st.DiscoveredPeers, st.PoolSize)
	}
	mu.Lock()
	defer mu.Unlock()
	if dialed["198.51.100.10:18888"] == 0 {
		t.Fatalf("expected discovered peer 198.51.100.10:18888 to be dialed, dialed=%v", dialed)
	}
}
