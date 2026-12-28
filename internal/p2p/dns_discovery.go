package p2p

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base32"
	"encoding/base64"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	"github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"
	"google.golang.org/protobuf/encoding/protowire"

	gotroncrypto "github.com/Redchar1992/go-tron/internal/crypto"
)

const (
	dnsTreeScheme    = "tree://"
	dnsRootPrefix    = "tree-root-v1:"
	dnsBranchPrefix  = "tree-branch:"
	dnsNodesPrefix   = "nodes:"
	dnsDefaultMax    = 64
	dnsDefaultBudget = 64
	dnsMaxLeafPeers  = 4
)

var dnsBase32NoPad = base32.StdEncoding.WithPadding(base32.NoPadding)

// TXTResolver abstracts DNS TXT record lookups for offline unit testing.
type TXTResolver interface {
	LookupTXT(ctx context.Context, name string) ([]string, error)
}

// DNSTreeURL is a parsed TRON EIP-1459 / TIP-356 DNS discovery URL:
// tree://<base32-compressed-secp256k1-pubkey>@<domain>.
type DNSTreeURL struct {
	Raw    string
	PubKey *secp256k1.PublicKey
	Domain string
}

// DNSDiscoveryOptions controls bounded traversal of a TRON DNS discovery tree.
type DNSDiscoveryOptions struct {
	Resolver   TXTResolver
	MaxNodes   int
	MaxQueries int
	// MaxPerIP caps how many discovered endpoints may share the same host IP
	// (0 disables per-IP capping). Useful because TRON leaf records often list
	// up to 5 ports on a single operator IP.
	MaxPerIP int
	// Shuffle randomizes branch selection order so repeated refreshes explore
	// different subtrees. Set DisableShuffle=true for deterministic tests.
	DisableShuffle bool
	// AllowPrivateIPs allows loopback/private endpoints (test fixtures only).
	AllowPrivateIPs bool
}

// DNSDiscoveryResult is the verified output of walking a TRON DNS tree.
type DNSDiscoveryResult struct {
	Domain  string
	Seq     uint64
	Peers   []string
	Queries int
}

// ParseDNSTreeURL parses and validates a TRON DNS tree URL such as:
// tree://AKMQMNAJJBL73LXWPXDI4I5ZWWIZ4AWO34DWQ636QOBBXNFXH3LQS@main.trondisco.net
func ParseDNSTreeURL(raw string) (DNSTreeURL, error) {
	raw = strings.TrimSpace(raw)
	if !strings.HasPrefix(raw, dnsTreeScheme) {
		return DNSTreeURL{}, fmt.Errorf("dns discovery: URL %q missing %q scheme", raw, dnsTreeScheme)
	}
	body := strings.TrimPrefix(raw, dnsTreeScheme)
	pubStr, domain, ok := strings.Cut(body, "@")
	if !ok || pubStr == "" || domain == "" {
		return DNSTreeURL{}, fmt.Errorf("dns discovery: URL %q must be tree://<pubkey>@<domain>", raw)
	}
	domain = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(domain)), ".")
	if domain == "" || strings.ContainsAny(domain, " /:@") {
		return DNSTreeURL{}, fmt.Errorf("dns discovery: invalid domain %q", domain)
	}
	pubBytes, err := dnsBase32NoPad.DecodeString(strings.ToUpper(pubStr))
	if err != nil {
		return DNSTreeURL{}, fmt.Errorf("dns discovery: decode base32 pubkey: %w", err)
	}
	if len(pubBytes) != 33 {
		return DNSTreeURL{}, fmt.Errorf("dns discovery: pubkey must be 33-byte compressed secp256k1, got %d", len(pubBytes))
	}
	pub, err := secp256k1.ParsePubKey(pubBytes)
	if err != nil {
		return DNSTreeURL{}, fmt.Errorf("dns discovery: invalid secp256k1 pubkey: %w", err)
	}
	return DNSTreeURL{Raw: raw, PubKey: pub, Domain: domain}, nil
}

// DiscoverDNSTreePeers resolves a TRON DNS discovery tree, cryptographically
// verifies the root secp256k1 signature and every visited branch/leaf content
// hash, and returns up to MaxNodes deduplicated host:port endpoints.
func DiscoverDNSTreePeers(ctx context.Context, rawURL string, opts DNSDiscoveryOptions) (*DNSDiscoveryResult, error) {
	tree, err := ParseDNSTreeURL(rawURL)
	if err != nil {
		return nil, err
	}
	resolver := opts.Resolver
	if resolver == nil {
		resolver = net.DefaultResolver
	}
	maxNodes := opts.MaxNodes
	if maxNodes <= 0 {
		maxNodes = dnsDefaultMax
	}
	maxQueries := opts.MaxQueries
	if maxQueries <= 0 {
		maxQueries = dnsDefaultBudget
	}

	queries := 1
	rootRecs, err := resolver.LookupTXT(ctx, tree.Domain)
	if err != nil {
		return nil, fmt.Errorf("dns discovery: lookup root %q: %w", tree.Domain, err)
	}
	var rootTXT string
	for _, r := range rootRecs {
		if strings.HasPrefix(r, dnsRootPrefix) {
			rootTXT = r
			break
		}
	}
	if rootTXT == "" {
		return nil, fmt.Errorf("dns discovery: no %s record at %q", dnsRootPrefix, tree.Domain)
	}

	root, err := parseAndVerifyDNSRoot(rootTXT, tree.PubKey)
	if err != nil {
		return nil, fmt.Errorf("dns discovery: verify root %q: %w", tree.Domain, err)
	}
	if root.NodeRoot == "" {
		return &DNSDiscoveryResult{Domain: tree.Domain, Seq: root.Seq, Queries: queries}, nil
	}

	// In randomized mode, run independent root-to-leaf random walks while
	// caching resolved internal branches so leaves are sampled uniformly across
	// distinct IP/region subtrees instead of exhausting one provider cluster.
	// In deterministic mode (DisableShuffle=true), use standard left-to-right DFS.
	seenPeer := make(map[string]struct{})
	perIP := make(map[string]int)
	peers := make([]string, 0, maxNodes)
	addLeafPeers := func(rec string, leafLimit int) {
		nodes, err := parseDNSNodesLeaf(rec, opts.AllowPrivateIPs)
		if err != nil {
			return
		}
		if !opts.DisableShuffle && len(nodes) > 1 {
			shuffleStrings(nodes)
		}
		addedFromLeaf := 0
		for _, addr := range nodes {
			if _, dup := seenPeer[addr]; dup {
				continue
			}
			if opts.MaxPerIP > 0 {
				host, _, err := net.SplitHostPort(addr)
				if err == nil && perIP[host] >= opts.MaxPerIP {
					continue
				}
				if err == nil {
					perIP[host]++
				}
			}
			seenPeer[addr] = struct{}{}
			peers = append(peers, addr)
			addedFromLeaf++
			if len(peers) >= maxNodes || (leafLimit > 0 && addedFromLeaf >= leafLimit) {
				break
			}
		}
	}

	if !opts.DisableShuffle {
		branchCache := make(map[string][]string)
		leafVisited := make(map[string]struct{})
		deadLabel := make(map[string]struct{})
		leafCap := dnsMaxLeafPeers
		if maxNodes < dnsMaxLeafPeers*2 {
			leafCap = maxNodes
		}

		for attempts := 0; attempts < maxQueries*2 && len(peers) < maxNodes && queries < maxQueries; attempts++ {
			if err := ctx.Err(); err != nil {
				break
			}
			cur := root.NodeRoot
			for depth := 0; depth < 16 && len(peers) < maxNodes && queries < maxQueries; depth++ {
				if _, visitedLeaf := leafVisited[cur]; visitedLeaf {
					break
				}
				if _, dead := deadLabel[cur]; dead {
					break
				}
				if children, cached := branchCache[cur]; cached {
					var candidates []string
					for _, ch := range children {
						if _, v := leafVisited[ch]; v {
							continue
						}
						if _, d := deadLabel[ch]; d {
							continue
						}
						candidates = append(candidates, ch)
					}
					if len(candidates) == 0 {
						deadLabel[cur] = struct{}{}
						break
					}
					shuffleStrings(candidates)
					cur = candidates[0]
					continue
				}

				fqdn := cur + "." + tree.Domain
				queries++
				recs, err := resolver.LookupTXT(ctx, fqdn)
				if err != nil {
					deadLabel[cur] = struct{}{}
					break
				}
				rec, ok := selectVerifiedDNSRecord(cur, recs)
				if !ok {
					deadLabel[cur] = struct{}{}
					break
				}
				switch {
				case strings.HasPrefix(rec, dnsBranchPrefix):
					rawChildren := parseDNSBranch(rec)
					children := make([]string, 0, len(rawChildren))
					for _, ch := range rawChildren {
						if ch != "" {
							children = append(children, ch)
						}
					}
					if len(children) == 0 {
						deadLabel[cur] = struct{}{}
						break
					}
					branchCache[cur] = children
					pick := append([]string(nil), children...)
					shuffleStrings(pick)
					cur = pick[0]
				case strings.HasPrefix(rec, dnsNodesPrefix):
					leafVisited[cur] = struct{}{}
					addLeafPeers(rec, leafCap)
					depth = 16
				default:
					deadLabel[cur] = struct{}{}
					depth = 16
				}
			}
		}
	} else {
		stack := []string{root.NodeRoot}
		visited := map[string]struct{}{root.NodeRoot: {}}
		for len(stack) > 0 && len(peers) < maxNodes && queries < maxQueries {
			if err := ctx.Err(); err != nil {
				break
			}
			last := len(stack) - 1
			label := stack[last]
			stack = stack[:last]

			fqdn := label + "." + tree.Domain
			queries++
			recs, err := resolver.LookupTXT(ctx, fqdn)
			if err != nil {
				continue // tolerate transient single-subdomain DNS errors
			}
			rec, ok := selectVerifiedDNSRecord(label, recs)
			if !ok {
				continue
			}
			switch {
			case strings.HasPrefix(rec, dnsBranchPrefix):
				children := parseDNSBranch(rec)
				for i, j := 0, len(children)-1; i < j; i, j = i+1, j-1 {
					children[i], children[j] = children[j], children[i]
				}
				for _, ch := range children {
					if ch == "" {
						continue
					}
					if _, dup := visited[ch]; dup {
						continue
					}
					visited[ch] = struct{}{}
					stack = append(stack, ch)
				}
			case strings.HasPrefix(rec, dnsNodesPrefix):
				addLeafPeers(rec, 0)
			}
		}
	}

	if !opts.DisableShuffle && len(peers) > 1 {
		shuffleStrings(peers)
	}
	return &DNSDiscoveryResult{
		Domain:  tree.Domain,
		Seq:     root.Seq,
		Peers:   peers,
		Queries: queries,
	}, nil
}

type dnsTreeRoot struct {
	NodeRoot string
	LinkRoot string
	Seq      uint64
}

func parseAndVerifyDNSRoot(txt string, expectedPub *secp256k1.PublicKey) (*dnsTreeRoot, error) {
	payloadB64 := strings.TrimPrefix(txt, dnsRootPrefix)
	raw, err := decodeBase64URL(payloadB64)
	if err != nil {
		return nil, fmt.Errorf("decode root base64: %w", err)
	}
	var contentBytes, sigB64Bytes []byte
	for b := raw; len(b) > 0; {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return nil, fmt.Errorf("malformed root protobuf tag")
		}
		b = b[n:]
		if typ != protowire.BytesType {
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return nil, fmt.Errorf("malformed root protobuf field %d", num)
			}
			b = b[m:]
			continue
		}
		val, m := protowire.ConsumeBytes(b)
		if m < 0 {
			return nil, fmt.Errorf("malformed root bytes field %d", num)
		}
		b = b[m:]
		switch num {
		case 1:
			contentBytes = val
		case 2:
			sigB64Bytes = val
		}
	}
	if len(contentBytes) == 0 || len(sigB64Bytes) == 0 {
		return nil, errors.New("root record missing content or signature")
	}

	root, err := decodeDNSRootContent(contentBytes)
	if err != nil {
		return nil, err
	}

	sigRaw, err := decodeBase64URL(string(sigB64Bytes))
	if err != nil {
		return nil, fmt.Errorf("decode root signature: %w", err)
	}
	if len(sigRaw) != 65 {
		return nil, fmt.Errorf("root signature length %d != 65", len(sigRaw))
	}
	if err := verifyDNSRootSignature(root, sigRaw, expectedPub); err != nil {
		return nil, err
	}
	return root, nil
}

func decodeDNSRootContent(content []byte) (*dnsTreeRoot, error) {
	out := &dnsTreeRoot{}
	for b := content; len(b) > 0; {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return nil, errors.New("malformed root content tag")
		}
		b = b[n:]
		switch {
		case num == 1 && typ == protowire.BytesType:
			s, m := protowire.ConsumeString(b)
			if m < 0 {
				return nil, errors.New("malformed eRoot")
			}
			out.NodeRoot = s
			b = b[m:]
		case num == 2 && typ == protowire.BytesType:
			s, m := protowire.ConsumeString(b)
			if m < 0 {
				return nil, errors.New("malformed lRoot")
			}
			out.LinkRoot = s
			b = b[m:]
		case num == 3 && typ == protowire.VarintType:
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return nil, errors.New("malformed seq")
			}
			out.Seq = v
			b = b[m:]
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return nil, fmt.Errorf("malformed root content field %d", num)
			}
			b = b[m:]
		}
	}
	return out, nil
}

// formatTreeRootSignedText reproduces Java protobuf DnsRoot.TreeRoot.toString(),
// which tronprotocol/libp2p RootEntry.java signs via Web3j Sign.signMessage
// (Keccak256 over the UTF-8 text format).
func (r *dnsTreeRoot) signedText() string {
	var b strings.Builder
	if r.NodeRoot != "" {
		fmt.Fprintf(&b, "eRoot: %q\n", r.NodeRoot)
	}
	if r.LinkRoot != "" {
		fmt.Fprintf(&b, "lRoot: %q\n", r.LinkRoot)
	}
	if r.Seq != 0 {
		fmt.Fprintf(&b, "seq: %d\n", r.Seq)
	}
	return b.String()
}

// verifyDNSRootSignature checks that sig ([r(32)||s(32)||v(1)]) over
// Keccak256(root.signedText()) recovers expectedPub, matching tronprotocol/libp2p
// Algorithm.verifySignature + RootEntry.toString().
func verifyDNSRootSignature(root *dnsTreeRoot, sig []byte, expectedPub *secp256k1.PublicKey) error {
	v := sig[64]
	if v == 0 || v == 1 {
		v += 27
	}
	if v < 27 || v > 30 {
		return fmt.Errorf("invalid recovery id %d", sig[64])
	}
	var compact [65]byte
	compact[0] = v
	copy(compact[1:65], sig[0:64])

	digest := gotroncrypto.Keccak256([]byte(root.signedText()))
	pub, _, err := ecdsa.RecoverCompact(compact[:], digest)
	if err != nil {
		return fmt.Errorf("recover root signer: %w", err)
	}
	if !bytes.Equal(pub.SerializeCompressed(), expectedPub.SerializeCompressed()) {
		return errors.New("root signature does not match pinned tree public key")
	}
	return nil
}

// dnsEntryHash computes the 26-char Base32 subdomain hash of a TRON DNS tree
// entry: Base32NoPad(Keccak256(txt)[:16]).
func dnsEntryHash(txt string) string {
	sum := gotroncrypto.Keccak256([]byte(txt))
	return dnsBase32NoPad.EncodeToString(sum[:16])
}

func selectVerifiedDNSRecord(label string, recs []string) (string, bool) {
	want := strings.ToUpper(strings.TrimSpace(label))
	for _, r := range recs {
		if !strings.HasPrefix(r, dnsBranchPrefix) && !strings.HasPrefix(r, dnsNodesPrefix) {
			continue
		}
		got := dnsEntryHash(r)
		// TRON/EIP-1459 subdomains may use a 16-byte (26-char) or prefix-abbreviated
		// base32 hash of Keccak256(entry). Require at least 13 chars (>= 65 bits).
		if len(want) >= 13 && strings.HasPrefix(got, want) {
			return r, true
		}
	}
	return "", false
}

func parseDNSBranch(txt string) []string {
	body := strings.TrimSpace(strings.TrimPrefix(txt, dnsBranchPrefix))
	if body == "" {
		return nil
	}
	parts := strings.Split(body, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func parseDNSNodesLeaf(txt string, allowPrivate bool) ([]string, error) {
	payloadB64 := strings.TrimSpace(strings.TrimPrefix(txt, dnsNodesPrefix))
	raw, err := decodeBase64URL(payloadB64)
	if err != nil {
		return nil, err
	}
	var out []string
	for b := raw; len(b) > 0; {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return nil, errors.New("malformed nodes leaf tag")
		}
		b = b[n:]
		if num == 1 && typ == protowire.BytesType {
			chunk, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return nil, errors.New("malformed node entry bytes")
			}
			b = b[m:]
			if addr, ok := decodeDNSNode(chunk, allowPrivate); ok {
				out = append(out, addr)
			}
			continue
		}
		m := protowire.ConsumeFieldValue(num, typ, b)
		if m < 0 {
			return nil, errors.New("malformed nodes leaf field")
		}
		b = b[m:]
	}
	return out, nil
}

func decodeDNSNode(chunk []byte, allowPrivate bool) (string, bool) {
	var ip4 string
	var port uint64
	for b := chunk; len(b) > 0; {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return "", false
		}
		b = b[n:]
		switch {
		case num == 1 && typ == protowire.BytesType:
			s, m := protowire.ConsumeString(b)
			if m < 0 {
				return "", false
			}
			ip4 = strings.TrimSpace(s)
			b = b[m:]
		case num == 2 && typ == protowire.VarintType:
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return "", false
			}
			port = v
			b = b[m:]
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return "", false
			}
			b = b[m:]
		}
	}
	if ip4 == "" || port == 0 || port > 65535 {
		return "", false
	}
	ip, err := netip.ParseAddr(ip4)
	if err != nil || !ip.Is4() || ip.IsUnspecified() || ip.IsMulticast() {
		return "", false
	}
	if !allowPrivate && (ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast()) {
		return "", false
	}
	return net.JoinHostPort(ip.String(), strconv.FormatUint(port, 10)), true
}

func decodeBase64URL(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	if b, err := base64.RawURLEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	return base64.URLEncoding.DecodeString(s)
}

func shuffleStrings(xs []string) {
	for i := len(xs) - 1; i > 0; i-- {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(i+1)))
		if err != nil {
			return
		}
		j := int(n.Int64())
		xs[i], xs[j] = xs[j], xs[i]
	}
}

// discoverPeersFromTrees queries all configured TRON DNS trees under timeout
// and returns deduplicated peers. Partial tree failures are ignored if at least
// one tree yields peers.
func discoverPeersFromTrees(ctx context.Context, urls []string, resolver TXTResolver, maxPerTree int, allowPrivate bool) ([]string, error) {
	if len(urls) == 0 {
		return nil, nil
	}
	dctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	seen := make(map[string]struct{})
	var all []string
	var lastErr error
	for _, u := range urls {
		res, err := DiscoverDNSTreePeers(dctx, u, DNSDiscoveryOptions{
			Resolver:        resolver,
			MaxNodes:        maxPerTree,
			MaxQueries:      dnsDefaultBudget,
			MaxPerIP:        2,
			AllowPrivateIPs: allowPrivate,
		})
		if err != nil {
			lastErr = err
			continue
		}
		for _, p := range res.Peers {
			if _, dup := seen[p]; dup {
				continue
			}
			seen[p] = struct{}{}
			all = append(all, p)
		}
	}
	if len(all) == 0 && lastErr != nil {
		return nil, lastErr
	}
	return all, nil
}
