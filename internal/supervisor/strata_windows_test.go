//go:build windows

package supervisor

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cheetahrunout/cr-agent/internal/protocol"
	"github.com/cheetahrunout/cr-agent/internal/stratalock"
)

// buildBridge builds cmd/crbridge for a test, into a folder of the test's own.
func buildBridge(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "crbridge.exe")
	cmd := exec.Command("go", "build", "-o", out, "../../cmd/crbridge")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building the bridge: %v\n%s", err, b)
	}
	return out
}

// realStrata is the launch of the real Strata from the folders a run names:
//
//	CRAGENT_STRATA_DIR   an install made by stratainstall (control\ and engine\, every file as strata.lock lists it)
//	CRAGENT_STRATA_PACK  a folder holding the Compact pack: the .strata, the PLE table, the MTP pack and tokenizer\,
//	                     readable by the AppContainer already (this test changes no permissions)
func realStrata(t *testing.T, s protocol.Settings) Config {
	t.Helper()
	dir, pack := os.Getenv("CRAGENT_STRATA_DIR"), os.Getenv("CRAGENT_STRATA_PACK")
	if dir == "" || pack == "" {
		t.Skip("CRAGENT_STRATA_DIR and CRAGENT_STRATA_PACK not set")
	}
	p := &stratalock.Pinned().Packs[0]
	model, _ := p.Role("model")
	ple, _ := p.Role("ple")
	mtp := filepath.Join(pack, "Qwen4-35B-A3B-MTP.strata")
	if _, err := os.Stat(mtp); err != nil {
		m, _ := p.Role("mtp")
		mtp = filepath.Join(pack, m.Path)
	}
	l := &StrataLaunch{Dir: dir, Bridge: buildBridge(t), Pack: p, Model: filepath.Join(pack, model.Path), PLE: filepath.Join(pack, ple.Path),
		MTP: mtp, Tokenizer: filepath.Join(pack, "tokenizer"), RAMReserveMiB: 16 << 10, VRAMReserveMB: StrataVRAMReserveMB}
	return Config{Engine: protocol.EngineStrata, Strata: l, Alias: "strata-test", Settings: s, Deadline: 4 * time.Minute, MemLimit: 56 << 30}
}

func strataSettings(ctx, people int, draft string) protocol.Settings {
	return protocol.Settings{Ctx: ctx, GPULayers: protocol.AllLayers(), Threads: 8, KVType: "int8", FlashAttn: "on", Parallel: &people,
		Engine: protocol.EngineStrata, Draft: draft}
}

// TestStrataNeedsTheTokenLock is the test the spike asked for (docs/strata-spike.md, "What stage 1 must change", item 1):
// started without the token lock, Strata's server rewrites its own default DACL and cannot start its engine in the
// AppContainer; with the lock it starts, serves and stops, and the job ends every process.
func TestStrataNeedsTheTokenLock(t *testing.T) {
	c := realStrata(t, strataSettings(8192, 1, "off"))
	strataNoLockForTest = true
	_, err := Start(context.Background(), c)
	strataNoLockForTest = false
	if !errors.Is(err, ErrEngineExited) {
		t.Fatalf("without the lock: %v", err)
	}
	t.Logf("without the lock: %v", err)

	e, err := Start(context.Background(), c)
	if err != nil {
		t.Fatalf("with the lock: %v", err)
	}
	pids := e.PIDs()
	t.Logf("with the lock: healthy in %v, %d processes in the job", e.Started, len(pids))
	if len(pids) < 3 {
		t.Errorf("the job holds %d processes, want the bridge, the server and the engine", len(pids))
	}
	base, key, _ := e.Target()
	client := &http.Client{Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true, DialContext: DialEngine}, Timeout: 2 * time.Minute}
	body := `{"messages":[{"role":"user","content":"Say hello in one word."}],"max_tokens":16,"stream":false}`
	req, _ := http.NewRequest(http.MethodPost, base+"/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := client.Do(req)
	if err != nil {
		e.Stop()
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(b), "choices") {
		e.Stop()
		t.Fatalf("answer %d: %.300s", resp.StatusCode, b)
	}
	// The bridge passes only what the agent asks.
	for _, path := range []string{"/", "/props", "/metrics", "/slots", "/v1/telemetry", "/v1/messages", "/health?x=1"} {
		req, _ := http.NewRequest(http.MethodGet, base+path, nil)
		req.Header.Set("Authorization", "Bearer "+key)
		if r, err := client.Do(req); err == nil {
			io.Copy(io.Discard, r.Body)
			r.Body.Close()
			if r.StatusCode != http.StatusNotFound {
				t.Errorf("%s through the bridge: %d", path, r.StatusCode)
			}
		}
	}
	e.Stop()
	for _, pid := range pids {
		if alive(pid) {
			t.Errorf("process %d is left after the stop", pid)
		}
	}
}

// TestStrataRefusesAWrongTokenizer: a converted tokenizer that is not the one the lock pins never reaches the server.
func TestStrataTokenizerCheck(t *testing.T) {
	want := stratalock.Pinned().Packs[0].TokenizerConverted
	dir := t.TempDir()
	tok := filepath.Join(dir, "tokenizer")
	os.MkdirAll(tok, 0o755)
	if err := converted(dir, tok, want); err == nil {
		t.Fatal("an empty folder passed")
	}
	for _, f := range want {
		os.WriteFile(filepath.Join(tok, f.Path), []byte("x"), 0o644)
	}
	if err := converted(dir, tok, want); err == nil {
		t.Fatal("wrong files passed")
	}
}

func alive(pid uint32) bool {
	out, _ := exec.Command("tasklist", "/FI", "PID eq "+itoa(pid), "/NH").Output()
	sc := bufio.NewScanner(strings.NewReader(string(out)))
	for sc.Scan() {
		if f := strings.Fields(sc.Text()); len(f) > 1 && f[1] == itoa(pid) {
			return true
		}
	}
	return false
}

func itoa(n uint32) string { b, _ := json.Marshal(n); return string(b) }
