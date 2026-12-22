package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strings"
)

const (
	planSchema        = "s5-v37-resource-inputs-v2"
	reviewSchema      = "s5-v37-resource-entry-review-v2"
	observationSchema = "s5-v37-resource-observation-v2"
	inventoryPin      = "8ff6e4bc683690404971bd28312a261359e6c18414548905d9fbd15cc78699d1"
	fixedPlatform     = "Linux/x86_64"
	fixedRelease      = "1.8.0_514-b01"
	control           = "control"
	instrumented      = "instrumented"
	maxJSON           = 1 << 20
	maxGuard          = 64 << 10
	maxRequest        = 96 << 10
)

var (
	roles    = [...]string{control, instrumented}
	fixedJar = map[string]string{
		control:      "39ee3f1276e0690d30f34635d261cae4a847654c66bbfdb85b95856b9df33264",
		instrumented: "e14aaca77d5959b507f211098ad26e3ee45bda8cc59b5a58cd7eec8cd97f9ea0",
	}
	hexPin   = regexp.MustCompile("^[a-f0-9]{64}$")
	pathText = regexp.MustCompile("^[A-Za-z0-9_.$/+-]+$")
	basename = regexp.MustCompile("^[A-Za-z0-9_.$+-]+[.]jar$")
)

// The reviewer supplies these pins out of band. Hashing a caller's files
// itself is not independent approval of their contents.
type independentPins struct{ plan, review string }

type view struct {
	Parent          string   `json:"parent"`
	SerialProcesses []string `json:"serialProcesses"`
	StartupArtifact string   `json:"startupArtifact"`
	Routing         string   `json:"routing"`
	Directory       string   `json:"workingDirectory,omitempty"`
	Launch          []string `json:"launchClasspath,omitempty"`
	Lookup          []string `json:"lookupClasspath,omitempty"`
}

func fixedView() view {
	return view{
		Parent: "bootstrap-only (null)", SerialProcesses: slices.Clone(roles[:]),
		StartupArtifact: "isolated independent probe only",
		Routing:         "verbatim metadata; peer stat permitted, secondary archive reads denied",
	}
}

type runtimePin struct {
	Platform string            `json:"platform"`
	Release  string            `json:"release"`
	Origin   string            `json:"origin"`
	Vendor   string            `json:"vendorArchiveSHA256"`
	Tree     string            `json:"treeSHA256"`
	Files    map[string]string `json:"filesSHA256"`
}

type occurrence struct {
	Name   string `json:"actualName"`
	Bytes  int    `json:"bytes"`
	Pos    int    `json:"centralOrdinal"`
	Offset int64  `json:"localHeaderReferenceOffset"`
	Review bool   `json:"requiresRoutingReview"`
	Digest string `json:"sha256"`
	Raw    string `json:"rawBase64"`
}

type archive struct {
	SHA256   string                  `json:"sha256"`
	Bytes    int                     `json:"bytes"`
	Metadata map[string][]occurrence `json:"metadata"`
}

type plan struct {
	Schema    string             `json:"schema"`
	Status    string             `json:"status"`
	Archive   string             `json:"archiveState"`
	Inventory string             `json:"inventorySHA256"`
	Verified  bool               `json:"inputPinsVerified"`
	PlanReady bool               `json:"runtimePlanReady"`
	Runtime   bool               `json:"runtimeVerified"`
	Lookup    bool               `json:"lookupPerformed"`
	Queries   map[string]int     `json:"actualQueries"`
	View      view               `json:"view"`
	URLs      map[string]string  `json:"lookupURLs"`
	Order     []string           `json:"order"`
	JDK       runtimePin         `json:"jdk"`
	Archives  map[string]archive `json:"archives"`
}

type entryReview struct {
	Schema   string `json:"schema"`
	Scope    string `json:"scope"`
	Platform string `json:"platform"`
	Plan     string `json:"planSHA256"`
	Entry    string `json:"entryId"`
	Root     string `json:"runRoot"`
	Policy   string `json:"policySHA256"`
	Runner   string `json:"runnerSHA256"`
	OS       string `json:"osRuntimeSHA256"`
	Source   string `json:"probeSourceSHA256"`
	Classes  string `json:"probeClassesSHA256"`
	View     view   `json:"view"`
	Routing  struct {
		Visibility string            `json:"visibility"`
		Metadata   map[string]string `json:"metadataSHA256"`
	} `json:"routingReview"`
}

type binding struct {
	Role      string `json:"role"`
	Plan      string `json:"planSHA256"`
	Review    string `json:"entryReviewSHA256"`
	Inventory string `json:"inventorySHA256"`
	Archive   string `json:"archiveSHA256"`
	View      view   `json:"view"`
	JDK       string `json:"jdkTreeSHA256"`
	Policy    string `json:"policySHA256"`
	Classes   string `json:"probeClassesSHA256"`
}

type roleInput struct {
	binding
	bytes     int
	order     []string
	peer      string // exact peer path, metadata or bare denied open only
	secondary []string
	metadata  string
}

func sha(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// Reject duplicate members (also case variants) before typed projection.
func strictJSON(raw []byte, dst any) error {
	if len(raw) == 0 || len(raw) > maxJSON {
		return errors.New("JSON missing or over byte limit")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var node func(int) error
	node = func(depth int) error {
		if depth > 24 {
			return errors.New("JSON nesting limit")
		}
		x, err := d.Token()
		if err != nil {
			return err
		}
		switch x {
		case json.Delim('{'):
			seen := map[string]bool{}
			for d.More() {
				k, err := d.Token()
				if err != nil {
					return err
				}
				key, ok := k.(string)
				if !ok || seen[strings.ToLower(key)] {
					return errors.New("duplicate/alias JSON field")
				}
				seen[strings.ToLower(key)] = true
				if err := node(depth + 1); err != nil {
					return err
				}
			}
		case json.Delim('['):
			for d.More() {
				if err := node(depth + 1); err != nil {
					return err
				}
			}
		default:
			return nil
		}
		_, err = d.Token()
		return err
	}
	if err := node(0); err != nil {
		return fmt.Errorf("invalid JSON: %w", err)
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return errors.New("trailing JSON")
	}
	return json.Unmarshal(raw, dst)
}

func canonical(p string) bool {
	return len(p) <= 512 && p != "/" && strings.HasPrefix(p, "/") && pathText.MatchString(p) && path.Clean(p) == p
}

func member(p string) bool {
	return len(p) > 0 && !strings.HasPrefix(p, "/") && canonical("/"+p)
}

func roleArtifact(url string) (string, error) {
	p := strings.TrimPrefix(url, "file:")
	if p == url || !canonical(p) || !strings.HasSuffix(p, ".jar") {
		return "", errors.New("lookup URL not one canonical local JAR")
	}
	return p, nil
}

func verifyPins(p independentPins, frozen, review []byte) error {
	if !hexPin.MatchString(p.plan) || !hexPin.MatchString(p.review) {
		return errors.New("BLOCKED: independent plan and entry-review pins required")
	}
	if len(frozen) > maxJSON || len(review) > maxJSON || sha(frozen) != p.plan || sha(review) != p.review {
		return errors.New("plan or entry-review SHA-256 mismatch")
	}
	return nil
}

// Not a general Manifest/JarIndex parser. Constrain every occurrence of
// the original S5 metadata to the narrow frozen shape or refuse.
func routes(a archive, jar string) ([]string, error) {
	const manifest = "META-INF/MANIFEST.MF"
	const index = "META-INF/INDEX.LIST"
	if len(a.Metadata) != 2 || len(a.Metadata[manifest]) != 1 || len(a.Metadata[index]) != 13 {
		return nil, errors.New("unexpected frozen metadata occurrence set")
	}
	var out []string
	for _, key := range []string{manifest, index} {
		last := 0
		for _, r := range a.Metadata[key] {
			b, err := base64.StdEncoding.Strict().DecodeString(r.Raw)
			if err != nil || len(b) != r.Bytes || len(b) == 0 || len(b) > 64<<10 ||
				sha(b) != r.Digest || r.Name != key || r.Pos <= last || r.Offset < 0 || r.Review != (key == index) {
				return nil, fmt.Errorf("invalid frozen %s occurrence", key)
			}
			last = r.Pos
			for _, c := range b {
				if c != '\n' && c != '\r' && (c < 32 || c > 126) {
					return nil, errors.New("non-ASCII routing metadata")
				}
			}
			rows := strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n")
			if key == manifest {
				// No continuation, extra section, or Class-Path.
				if len(rows) != 4 || rows[0] != "Manifest-Version: 1.0" ||
					rows[1] != "Main-Class: org.tron.program.FullNode" || rows[2] != "" || rows[3] != "" {
					return nil, errors.New("unexpected manifest routing fields")
				}
				continue
			}
			if len(rows) < 5 || rows[0] != "JarIndex-Version: 1.0" || rows[1] != "" ||
				!basename.MatchString(rows[2]) {
				return nil, errors.New("unsupported JarIndex route")
			}
			for _, row := range rows[3:] {
				if row != "" && (!member(row) || strings.HasSuffix(row, ".jar")) {
					return nil, errors.New("ambiguous JarIndex route/member")
				}
			}
			target := path.Join(path.Dir(jar), rows[2])
			if target == jar || slices.Contains(out, target) {
				return nil, errors.New("JarIndex routes to own archive or repeats route")
			}
			out = append(out, target)
		}
	}
	return out, nil
}

func unpackPlan(frozen []byte) (plan, error) {
	var p plan
	if err := strictJSON(frozen, &p); err != nil {
		return p, err
	}
	if p.Schema != planSchema || p.Status != "BLOCKED" || p.Archive != "REVIEW_REQUIRED" ||
		p.Inventory != inventoryPin || !p.Verified || p.PlanReady || p.Runtime || p.Lookup ||
		len(p.Queries) != 2 || len(p.URLs) != 2 || len(p.Archives) != 2 ||
		!reflect.DeepEqual(p.View, fixedView()) || len(p.Order) != 267 ||
		p.JDK.Platform != fixedPlatform || p.JDK.Release != fixedRelease ||
		!hexPin.MatchString(p.JDK.Tree) || !hexPin.MatchString(p.JDK.Vendor) {
		return p, errors.New("not the frozen S5 v2 scope")
	}
	files := []string{"release", "bin/java", "jre/lib/rt.jar", "jre/lib/amd64/server/libjvm.so",
		"jre/lib/amd64/libjava.so", "jre/lib/amd64/libzip.so", "jre/lib/amd64/libnet.so"}
	if len(p.JDK.Files) != len(files) {
		return p, errors.New("unexpected JDK file pin set")
	}
	for _, name := range files {
		if !hexPin.MatchString(p.JDK.Files[name]) {
			return p, fmt.Errorf("missing JDK pin: %s", name)
		}
	}
	parents := map[string]bool{}
	for _, role := range roles {
		a, ok := p.Archives[role]
		jar, err := roleArtifact(p.URLs[role])
		q, hasQuery := p.Queries[role]
		if !ok || err != nil || !hasQuery || q != 0 || a.SHA256 != fixedJar[role] ||
			a.Bytes <= 0 || a.Bytes > 256<<20 || parents[path.Dir(jar)] {
			return p, fmt.Errorf("%s: archive pin/size or separate path not bound", role)
		}
		parents[path.Dir(jar)] = true
		if _, err := routes(a, jar); err != nil {
			return p, fmt.Errorf("%s: %w", role, err)
		}
	}
	seen := map[string]bool{}
	for i, name := range p.Order {
		if !member(name) || seen[name] {
			return p, fmt.Errorf("invalid frozen query slot %d", i+1)
		}
		seen[name] = true
	}
	return p, nil
}

func metadataDigest(raw []byte, role string) (string, error) {
	var value map[string]any
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if err := d.Decode(&value); err != nil {
		return "", err
	}
	v, _ := value["archives"].(map[string]any)
	a, _ := v[role].(map[string]any)
	m, _ := a["metadata"].(map[string]any)
	if m == nil {
		return "", errors.New("metadata digest input missing")
	}
	doc, err := json.Marshal(m) // recursive key order/compact separators as in v2 metadata_pin
	if err != nil {
		return "", err
	}
	return sha(doc), nil
}

type approvedInputs struct {
	plan   plan
	review entryReview
	pins   independentPins
}

func bindReviewed(frozen, reviewRaw []byte, pins independentPins) (approvedInputs, error) {
	var result approvedInputs
	if err := verifyPins(pins, frozen, reviewRaw); err != nil {
		return result, err
	}
	p, err := unpackPlan(frozen)
	if err != nil {
		return result, err
	}
	var rev entryReview
	if err := strictJSON(reviewRaw, &rev); err != nil {
		return result, err
	}
	if rev.Schema != reviewSchema || rev.Scope != "resource-only" || rev.Platform != fixedPlatform ||
		rev.Plan != pins.plan || len(rev.Entry) == 0 || len(rev.Entry) > 96 || !pathText.MatchString(rev.Entry) ||
		!canonical(rev.Root) || !reflect.DeepEqual(rev.View, fixedView()) || rev.Routing.Visibility != fixedView().Routing ||
		len(rev.Routing.Metadata) != 2 {
		return result, errors.New("review does not bind the fixed v2 entry")
	}
	for _, pin := range []string{rev.Policy, rev.Runner, rev.OS, rev.Source, rev.Classes} {
		if !hexPin.MatchString(pin) {
			return result, errors.New("review has a missing policy/runtime/runner/reader pin")
		}
	}
	for _, role := range roles {
		got, err := metadataDigest(frozen, role)
		if err != nil || got != rev.Routing.Metadata[role] {
			return result, fmt.Errorf("%s: review metadata digest mismatch", role)
		}
	}
	return approvedInputs{p, rev, pins}, nil
}

func (a approvedInputs) forRole(role string) (roleInput, error) {
	if role != control && role != instrumented {
		return roleInput{}, errors.New("unknown role")
	}
	peer := control
	if role == control {
		peer = instrumented
	}
	src, err := roleArtifact(a.plan.URLs[role])
	if err != nil {
		return roleInput{}, err
	}
	other, err := roleArtifact(a.plan.URLs[peer])
	if err != nil {
		return roleInput{}, err
	}
	arch := a.plan.Archives[role]
	secondary, err := routes(arch, src)
	if err != nil {
		return roleInput{}, err
	}
	v := fixedView()
	v.Directory = a.review.Root + "/" + role
	v.Launch = []string{a.review.Root + "/probe/classes"}
	v.Lookup = []string{a.plan.URLs[role]}
	if !canonical(v.Directory) || !canonical(v.Launch[0]) {
		return roleInput{}, errors.New("role layout exceeds path bound")
	}
	return roleInput{
		binding: binding{role, a.pins.plan, a.pins.review, a.plan.Inventory, arch.SHA256,
			v, a.plan.JDK.Tree, a.review.Policy, a.review.Classes},
		bytes: arch.Bytes, order: slices.Clone(a.plan.Order), peer: other,
		secondary: secondary, metadata: a.review.Routing.Metadata[role],
	}, nil
}

type requestFrame struct {
	RequestSHA, GuardSHA string
	Bytes                []byte
}

func frame(r roleInput, guard []byte) (requestFrame, error) {
	if len(guard) == 0 || len(guard) > maxGuard || len(r.order) != 267 ||
		len(r.View.Launch) != 1 || len(r.View.Lookup) != 1 {
		return requestFrame{}, errors.New("missing before-lookup proof or incomplete lookup input")
	}
	g := sha(guard)
	lines := []string{
		"G07-RESOURCE-READ-V2", "mode=reviewed", "role=" + r.Role,
		"planSHA256=" + r.Plan, "inventorySHA256=" + r.Inventory, "entryReviewSHA256=" + r.Review,
		"archiveSHA256=" + r.Archive, fmt.Sprintf("archiveBytes=%d", r.bytes),
		"jdkTreeSHA256=" + r.JDK, "policySHA256=" + r.Policy, "probeClassesSHA256=" + r.Classes,
		"beforeLookupSHA256=" + g, "workingDirectory=" + r.View.Directory,
		"launchClasspath=" + r.View.Launch[0], "lookupFileURL=" + r.View.Lookup[0],
		"queryCount=267",
	}
	req := []byte(strings.Join(append(lines, r.order...), "\n") + "\n")
	if len(req) > maxRequest {
		return requestFrame{}, errors.New("lookup request exceeds byte limit")
	}
	return requestFrame{sha(req), g, bytes.Join([][]byte{req, guard}, []byte("\n"))}, nil
}
