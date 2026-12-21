package router

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// Rows shaped like the three live horus-supervisor rows: the host string as the row carries it (the M5's
// hostname is literally "Mac") and a machine id. The ids here are MADE UP: the repository is public, so a real
// id must never appear in it (TestNoRawBuiltinIDInTheSource enforces that for the built-in table).
var realRows = []BeaconRow{
	{Host: "M1.local", MachineID: "AAAAAAAA-1111-4111-8111-111111111111", ThreadID: "thr-5c03c7ab0cfa2771"},
	{Host: "Mac", MachineID: "BBBBBBBB-2222-4222-8222-222222222222", ThreadID: "thr-f951bcd3db37c88f"},
	{Host: "M5-Studio", MachineID: "CCCCCCCC-3333-4333-8333-333333333333", ThreadID: "thr-5a64211bbc390cf5"},
}

// The registry as it is on origin/main: names and models, no machine ids.
func bareRegistry() []Machine {
	return []Machine{
		{ID: "M1", Model: "MacBookPro18,1"},
		{ID: "M5", Model: "Mac17,6"},
		{ID: "M5-Studio", Model: "Mac17,14"},
	}
}

// realRegistry is the registry with the made-up ids' fingerprints, standing in for the built-in table.
func realRegistry() []Machine {
	r := bareRegistry()
	for i := range r {
		r[i].MachineIDSHA256 = machineFingerprint(realRows[i].MachineID)
	}
	return r
}

func TestFingerprintIsPrefixedUppercaseSHA256(t *testing.T) {
	const id = "aaaaaaaa-1111-4111-8111-111111111111"
	sum := sha256.Sum256([]byte("sirsi-peer-v1:" + strings.ToUpper(id)))
	want := hex.EncodeToString(sum[:])
	if got := machineFingerprint(id); got != want || len(got) != 64 {
		t.Fatalf("fingerprint = %q, want %q", got, want)
	}
	if machineFingerprint(strings.ToUpper(id)) != want {
		t.Fatal("case must not matter")
	}
	if machineFingerprint("") != "" || machineFingerprint("  ") != "" {
		t.Fatal("an empty id has no fingerprint")
	}
}

func TestEmptyIDNeverMatches(t *testing.T) {
	ms := realRegistry()
	ms[0].MachineIDSHA256 = "" // a registry entry with no fingerprint must not match an empty id
	if id, _ := recognizeRow(ms, "nowhere", "", "", ""); id != "" {
		t.Fatalf("empty row id placed on %q", id)
	}
	if id, _ := recognizeSelf(ms, "Mac99,1", "", "nowhere"); id != "" {
		t.Fatalf("empty own id recognized as %q", id)
	}
}

func TestBuiltinTableHoldsOnlyFingerprints(t *testing.T) {
	seen := map[string]bool{}
	for _, b := range builtinMachineIDs {
		if len(b.MachineIDSHA256) != 64 || strings.Trim(b.MachineIDSHA256, "0123456789abcdef") != "" || seen[b.MachineIDSHA256] {
			t.Errorf("%s: built-in entry is not a unique lowercase hex SHA-256: %q", b.ID, b.MachineIDSHA256)
		}
		seen[b.MachineIDSHA256] = true
	}
	if len(builtinMachineIDs) != 3 {
		t.Fatalf("want the three admitted Macs, got %d", len(builtinMachineIDs))
	}
}

var uuidShape = regexp.MustCompile(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)

// rawIDsInDir returns every UUID-shaped string in the .go files of dir whose fingerprint is in fps.
func rawIDsInDir(dir string, fps map[string]bool) ([]string, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		return nil, err
	}
	var hits []string
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		for _, m := range uuidShape.FindAllString(string(b), -1) {
			if fps[machineFingerprint(m)] {
				hits = append(hits, filepath.Base(f))
			}
		}
	}
	return hits, nil
}

// The repository is public: no Go file here may hold the raw form of an id whose fingerprint is built in.
// The failure message names the file only, never the id.
func TestNoRawBuiltinIDInTheSource(t *testing.T) {
	fps := map[string]bool{}
	for _, b := range builtinMachineIDs {
		fps[b.MachineIDSHA256] = true
	}
	hits, err := rawIDsInDir(".", fps)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 0 {
		t.Fatalf("a raw machine id is in the source of: %v", hits)
	}
	// negative control: the same scan does flag a file that holds an id with a registered fingerprint
	dir := t.TempDir()
	const planted = "DDDDDDDD-4444-4444-8444-444444444444"
	if err := os.WriteFile(filepath.Join(dir, "leak.go"), []byte("package x\nvar id = \""+planted+"\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	hits, err = rawIDsInDir(dir, map[string]bool{machineFingerprint(planted): true})
	if err != nil || len(hits) != 1 || hits[0] != "leak.go" {
		t.Fatalf("scan must flag the planted id: %v %v", hits, err)
	}
}

func TestRealRowsEveryMacIsPlacedOnItsRegistryName(t *testing.T) {
	ms, _ := registryWithFallback(realRegistry(), nil)
	want := map[string]string{"M1.local": "M1", "Mac": "M5", "M5-Studio": "M5-Studio"}
	for _, r := range realRows {
		id, why := recognizeRow(ms, r.Host, r.MachineID, "", "")
		if id != want[r.Host] {
			t.Errorf("row host %q placed on %q (%s), want %q", r.Host, id, why, want[r.Host])
		}
	}
	// the old name-only matcher cannot place the M5: this is the bug found live
	if got := machineForHost("Mac", realRegistry()); got != "" {
		t.Fatalf("name matching alone must not place host \"Mac\": %q", got)
	}
}

func TestRealMacsRecognizeThemselvesByModel(t *testing.T) {
	ms, _ := registryWithFallback(realRegistry(), nil)
	for _, c := range []struct{ host, model, mid, want string }{
		{"M1.local", "MacBookPro18,1", realRows[0].MachineID, "M1"},
		{"Mac", "Mac17,6", realRows[1].MachineID, "M5"},
		{"M5-Studio", "Mac17,14", realRows[2].MachineID, "M5-Studio"},
		// before any machine id is in the registry, hw.model alone is enough
		{"Mac", "Mac17,6", "", "M5"},
	} {
		reg := ms
		if c.mid == "" {
			reg = realRegistry()
		}
		if id, why := recognizeSelf(reg, c.model, c.mid, c.host); id != c.want {
			t.Errorf("host %q model %s: self = %q (%s), want %q", c.host, c.model, id, why, c.want)
		}
	}
}

func TestRecognitionNeverGuesses(t *testing.T) {
	ms, _ := registryWithFallback(realRegistry(), nil)
	// unknown model, unknown machine id
	if id, _ := recognizeSelf(ms, "Mac99,1", "FFFFFFFF-0000-0000-0000-000000000000", "Mac"); id != "" {
		t.Errorf("unknown Mac recognized as %q", id)
	}
	// two registered Macs with the same model: ambiguous
	dup := []Machine{{ID: "A", Model: "X1"}, {ID: "B", Model: "X1"}}
	if id, _ := recognizeSelf(dup, "X1", "", "host"); id != "" {
		t.Errorf("ambiguous model recognized as %q", id)
	}
	// the hostname names a different registered Mac than the model does
	if id, why := recognizeSelf(realRegistry(), "Mac17,6", "", "M1.local"); id != "" {
		t.Errorf("conflicting hostname recognized as %q (%s)", id, why)
	}
	// a row whose host says M1 but whose machine id belongs to the Studio
	if id, _ := recognizeRow(ms, "M1.local", realRows[2].MachineID, "", ""); id != "" {
		t.Errorf("row with conflicting id and name placed on %q", id)
	}
	// a row with the right name but a machine id the registry knows is somebody else's
	if id, _ := recognizeRow(ms, "M1.local", "11111111-2222-3333-4444-555555555555", "", ""); id != "" {
		t.Errorf("name match with a foreign machine id placed on %q", id)
	}
	// retired Mac is never "self"
	r := realRegistry()
	r[1].Retired = true
	if id, _ := recognizeSelf(r, "Mac17,6", "", "Mac"); id != "" {
		t.Errorf("retired Mac recognized as self: %q", id)
	}
}

func TestRegistryFallbackWhenUnreadable(t *testing.T) {
	ms, note := registryWithFallback(nil, errors.New("no machines.json in this checkout"))
	if len(ms) != 3 || note == "" {
		t.Fatalf("fallback = %v %q", ms, note)
	}
	// a registry value wins over the built-in id, and retired is kept
	reg := bareRegistry()
	reg[0].MachineIDSHA256 = "REGISTRY-WINS"
	reg[2].Retired = true
	merged, note := registryWithFallback(reg, nil)
	if note != "" || merged[0].MachineIDSHA256 != "REGISTRY-WINS" || merged[1].MachineIDSHA256 != builtinMachineIDs[1].MachineIDSHA256 || !merged[2].Retired {
		t.Fatalf("merge wrong: %+v %q", merged, note)
	}
}

// End to end through the duty's own mapping: the M5 sees M1 and the Studio beating and acts on a silent M1,
// and M1 sees the M5 (host "Mac") beating, which the old code never could.
func TestRealRowsDriveTheDutyFromTheM5(t *testing.T) {
	ms, _ := registryWithFallback(realRegistry(), nil)
	self, _ := recognizeSelf(ms, "Mac17,6", realRows[1].MachineID, "Mac")
	if self != "M5" {
		t.Fatalf("self = %q", self)
	}
	p := newPeerHarness(t, self)
	p.h.Machines = ms
	seq := 0
	p.h.Beats = func(context.Context) (map[string]time.Time, error) {
		rows := make([]BeaconRow, len(realRows))
		copy(rows, realRows)
		for i := range rows {
			rows[i].LastSeen = time.Date(2026, 12, 20, 3, 0, 0, 0, time.UTC).Add(time.Duration(seq) * time.Second)
			if rows[i].Host == "M1.local" && seq > 1 {
				rows[i].LastSeen = time.Date(2026, 12, 20, 3, 0, 1, 0, time.UTC) // M1 stops beating after tick 1
			}
		}
		seq++
		return beatsFromRows(rows, ms, self, realRows[1].MachineID, nil), nil
	}
	p.result = PeerRunResult{Exit: 10}
	for i := 0; i < 8; i++ {
		p.now = p.now.Add(time.Minute)
		p.h.Tick(context.Background())
	}
	if len(p.runs) != 1 || p.runs[0] != "M1" {
		t.Fatalf("the M5 must repair a silent M1 exactly once, got %v (logs %v)", p.runs, p.logs)
	}
}

func TestUnplacedRowIsReportedNotGuessed(t *testing.T) {
	ms := bareRegistry() // no ids, name-only: the M5's row cannot be placed
	var unplaced []string
	beats := beatsFromRows(realRows, ms, "M1", realRows[0].MachineID, func(r BeaconRow, why string) { unplaced = append(unplaced, r.ThreadID+": "+why) })
	if _, ok := beats["M5"]; ok || len(unplaced) != 1 || !strings.Contains(unplaced[0], "thr-f951bcd3db37c88f") {
		t.Fatalf("beats=%v unplaced=%v", beats, unplaced)
	}
}

func TestSSHRunnerEndpointOrder(t *testing.T) {
	useFleetPeers(t)
	old := sshOnceFn
	t.Cleanup(func() { sshOnceFn = old })
	var tried []string
	script := []PeerRunResult{{Exit: 255}, {Exit: 10}}
	sshOnceFn = func(_ context.Context, argv []string) PeerRunResult {
		for _, a := range argv {
			if strings.HasPrefix(a, "-oHostName=") {
				tried = append(tried, strings.TrimPrefix(a, "-oHostName="))
			}
		}
		r := script[0]
		script = script[1:]
		return r
	}
	res := sshRunnerWith("/usr/bin/true")(context.Background(), "M5")
	if res.Exit != 10 || strings.Join(tried, ",") != "192.0.2.2,peer-b.local" {
		t.Fatalf("tailnet first then .local only after 255: res=%+v tried=%v", res, tried)
	}
	// a real answer from the tailnet address never tries .local
	tried, script = nil, []PeerRunResult{{Exit: 12}}
	if r := sshRunnerWith("/usr/bin/true")(context.Background(), "M1"); r.Exit != 12 || len(tried) != 1 {
		t.Fatalf("non-255 must stop at the first address: %+v %v", r, tried)
	}
	// both addresses unreachable: unreachable, once each
	tried, script = nil, []PeerRunResult{{Exit: 255}, {Exit: 255}}
	if r := sshRunnerWith("/usr/bin/true")(context.Background(), "M5-Studio"); r.Exit != 255 || len(tried) != 2 {
		t.Fatalf("both fail: %+v %v", r, tried)
	}
	// an expired budget stops before the second address
	ctx, cancel := context.WithCancel(context.Background())
	tried, script = nil, []PeerRunResult{{Exit: 255}, {Exit: 0}}
	sshOnceFn = func(_ context.Context, argv []string) PeerRunResult {
		tried = append(tried, argv[len(argv)-2])
		cancel()
		return PeerRunResult{Exit: 255}
	}
	if sshRunnerWith("/usr/bin/true")(ctx, "M1"); len(tried) != 1 {
		t.Fatalf("budget spent: must not try a second address: %v", tried)
	}
	if res := sshRunnerWith("x")(context.Background(), "nope"); res.Err == nil {
		t.Fatal("unknown machine must be an error")
	}
}

// Real ssh, opt-in: SIRSI_PEER_SSH_LIVE=<machine id> runs /usr/bin/true on that peer through the production
// route and argv (never the guard).
func TestPeerSSHLiveTrue(t *testing.T) {
	id := os.Getenv("SIRSI_PEER_SSH_LIVE")
	if id == "" {
		t.Skip("set SIRSI_PEER_SSH_LIVE=M1|M5|M5-Studio to run a real ssh of /usr/bin/true")
	}
	path, err := peerFleetPathFn()
	if err == nil {
		var tg map[string]peerTarget
		if tg, err = loadPeerTargets(path); err == nil {
			setPeerTargets(tg)
		}
	}
	if err != nil {
		t.Skipf("no usable fleet-peers file: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), PeerHealBudget)
	defer cancel()
	res := sshRunnerWith("/usr/bin/true")(ctx, id)
	if res.Err != nil || res.Exit != 0 {
		t.Fatalf("ssh /usr/bin/true on %s: %+v", id, res)
	}
}
