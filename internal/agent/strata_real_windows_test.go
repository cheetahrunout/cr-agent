//go:build windows

package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf16"
	"unsafe"

	"github.com/coder/websocket"
	"golang.org/x/sys/windows"

	"github.com/cheetahrunout/cr-agent/internal/hf"
	"github.com/cheetahrunout/cr-agent/internal/hw"
	"github.com/cheetahrunout/cr-agent/internal/link"
	"github.com/cheetahrunout/cr-agent/internal/models"
	"github.com/cheetahrunout/cr-agent/internal/protocol"
	"github.com/cheetahrunout/cr-agent/internal/store"
	"github.com/cheetahrunout/cr-agent/internal/stratainstall"
	"github.com/cheetahrunout/cr-agent/internal/supervisor"
)

// TestStrataReal is Strata through the agent's own code path, end to end, with the real Strata 0.2.29 and the real Compact
// pack on the GPU, in the AppContainer behind the bridge (rulings B85 and B89). It needs the PC of the spike, so it runs
// only when asked:
//
//	CRAGENT_STRATA_DIR=<an install made by stratainstall>
//	CRAGENT_STRATA_MODELS=<a model folder holding the Compact pack in a folder of its own, readable by the AppContainer>
//	go test -timeout 60m -v -run TestStrataReal ./internal/agent
//
// It adds the pack with Add model files (B64), checks the refusals, loads, answers (a stream with usage, a tool call, a
// request over the context), cancels, unloads, loads again, shares between two people, and drafts on and off; it records
// the numbers; and it checks that nothing was written outside the container's folder, that no process of Strata connected
// anywhere but 127.0.0.1, and that no prompt text reached the agent log or any file in the container's folder.
func TestStrataReal(t *testing.T) {
	dir, modelsDir := os.Getenv("CRAGENT_STRATA_DIR"), os.Getenv("CRAGENT_STRATA_MODELS")
	if dir == "" || modelsDir == "" {
		t.Skip("CRAGENT_STRATA_DIR and CRAGENT_STRATA_MODELS not set")
	}
	const sentinel = "ZQXSENTINEL-4K7P"
	home := t.TempDir()
	supervisor.ScopeContainer(home)
	if err := supervisor.ResetSandbox(); err != nil {
		t.Fatal(err)
	}
	container, err := supervisor.ContainerFolder()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { supervisor.DeleteContainer() })
	bridge := filepath.Join(t.TempDir(), "crbridge.exe")
	if b, err := exec.Command("go", "build", "-o", bridge, "../../cmd/crbridge").CombinedOutput(); err != nil {
		t.Fatalf("building the bridge: %v\n%s", err, b)
	}
	before := snapshot(t, dir, modelsDir)

	st, err := store.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	logs := &syncBuffer{}
	log := slog.New(slog.NewJSONHandler(io.MultiWriter(logs), &slog.HandlerOptions{Level: slog.LevelDebug}))
	hfc, _ := hf.New(hf.Options{})
	mm, err := models.New(models.Options{Store: st, Dir: modelsDir, HF: hfc, Log: log})
	if err != nil {
		t.Fatal(err)
	}
	// Add model files…: the pack, every file hashed against the lock.
	var pick []models.Found
	for _, f := range mm.Scan().Found {
		if f.Pack != "" {
			pick = append(pick, f)
		}
	}
	if len(pick) != 1 {
		t.Fatalf("the scan found %d packs", len(pick))
	}
	t0 := time.Now()
	res := mm.Import(context.Background(), pick, nil)
	if len(res) != 1 || res[0].Err != "" {
		t.Fatalf("import: %+v", res)
	}
	modelID := res[0].ModelID
	t.Logf("pack added as %s: %d files, hashed in %v", modelID, len(pick[0].Files), time.Since(t0).Round(time.Second))

	sys, _ := hw.QuerySystem(home)
	var strataOn atomic.Bool
	strataOn.Store(true)
	var driver atomic.Value
	driver.Store("")
	cfg := Config{Version: "0.2.9", LlamaTag: "b13056", LogicalCores: 16, Log: log, Models: mm, Store: st,
		RAMTotal: int64(sys.RAMTotalMB) << 20, MemLimit: uint64(sys.RAMTotalMB-4096) << 20,
		ModelGrant: func() string { return "" }, // the pack's folder is readable already: this test changes no permissions
		GPUFree:    func(ctx context.Context) (int64, error) { return hw.GPUFree(ctx, -1) },
		GPUInUse: func(ctx context.Context, pid uint32) (bool, error) {
			pids, err := hw.ComputePIDs(ctx)
			return pids[pid], err
		},
		Hardware: func(ctx context.Context) protocol.Hardware {
			h, _ := hw.Report(ctx, home)
			if d := driver.Load().(string); d != "" {
				h.Driver = d
			}
			return h
		},
		Strata: &StrataConfig{Bridge: bridge, Check: func() error { return stratainstall.Verify(dir) },
			Installed: func() (string, string) {
				if !strataOn.Load() {
					return "", "the host has not turned Strata on"
				}
				return dir, ""
			}},
	}
	a := New(cfg)
	hubs := make(chan *hub, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		c.SetReadLimit(link.MaxPayload)
		hubs <- &hub{t: t, conn: c, ctx: context.Background()}
		<-r.Context().Done()
	}))
	defer srv.Close()
	a.Connect("ws"+strings.TrimPrefix(srv.URL, "http")+"/agent", "crm_x_y")
	defer a.Shutdown()
	h := <-hubs
	hello := h.next("hello", 10*time.Second)
	h.send(`{"v":1,"t":"welcome","proto":"1.1","mode":"normal","ping_interval_s":25,"limits":{}}`)
	engines, _ := json.Marshal(hello["engines"])
	t.Logf("hello.engines: %s", engines)
	var ready bool
	for _, e := range hello["engines"].([]any) {
		m := e.(map[string]any)
		ready = ready || (m["id"] == "strata" && m["version"] == "0.2.29" && m["state"] == "ready")
	}
	if !ready || !strings.Contains(fmt.Sprint(hello["capabilities"]), "engines") {
		t.Fatalf("hello does not offer Strata: %s", engines)
	}

	// The net sampler watches every process of Strata's from here on.
	stopNet := watchNet(t, dir, bridge)

	cmdN := 0
	var lastStatus map[string]any
	cmd := func(op, args string) map[string]any {
		t.Helper()
		cmdN++
		id := fmt.Sprintf("c-01JCKZ3Q9X8YB7N6M5P4R3S%03d", cmdN)
		h.send(fmt.Sprintf(`{"v":1,"t":"cmd","id":%q,"op":%q,"args":%s}`, id, op, args))
		return h.until(op, 10*time.Minute, func(m map[string]any) bool {
			if m["t"] == "status" {
				lastStatus = m
			}
			return m["id"] == id && (m["t"] == "cmd.done" || m["t"] == "cmd.err")
		})
	}
	load := func(ctx, people int, draft, kv string) map[string]any {
		return cmd("load", fmt.Sprintf(`{"model_id":%q,"settings":{"ctx":%d,"gpu_layers":"all","threads":8,"kv_type":%q,"flash_attn":"on","parallel":%d,"engine":"strata","draft":%q}}`,
			modelID, ctx, kv, people, draft))
	}
	refused := func(what string, f map[string]any, code, field string) {
		t.Helper()
		if f["t"] != "cmd.err" || f["code"] != code || (field != "" && f["field"] != field) {
			t.Fatalf("%s: %v", what, f)
		}
		t.Logf("refused, %s: %s %v %q", what, f["code"], f["field"], f["message"])
	}

	// Refusals before anything starts.
	strataOn.Store(false)
	refused("engine not turned on", load(32768, 1, "on", "int8"), protocol.ErrEngineUnavailable, "")
	strataOn.Store(true)
	driver.Store("575.51")
	a.Hello()
	refused("driver below the floor", load(32768, 1, "on", "int8"), protocol.ErrEngineUnavailable, "")
	driver.Store("")
	a.Hello()
	refused("context over the bound", load(300000, 1, "on", "int8"), protocol.ErrBadSetting, "ctx")
	refused("too little context a person", load(8192, 4, "off", "int8"), protocol.ErrBadSetting, "ctx")
	refused("a cache type Strata does not list", load(32768, 1, "off", "f16"), protocol.ErrBadSetting, "kv_type")
	refused("a file not in the lock", cmd("download", `{"model_id":"x-pack","repo":"strata-engine/Qwen4-35B-A3B-Strata","commit":"be0314cb8e869650794a139c336a62af475ec561","files":["Qwen4-35B-A3B-Ultra.strata"],"kind":"strata"}`),
		protocol.ErrDenied, "files")

	baseline := gpuUsedMB(t)
	reqN := 0
	send := func(stream bool, body map[string]any) string {
		t.Helper()
		reqN++
		rid := fmt.Sprintf("r-01JCKZ3Q9X8YB7N6M5P4R3S%03d", reqN)
		b, _ := json.Marshal(body)
		h.send(fmt.Sprintf(`{"v":1,"t":"req","id":%q,"path":"/v1/chat/completions","stream":%v,"body":%s}`, rid, stream, b))
		return rid
	}
	type answer struct {
		status   float64
		payloads []string
		reason   any
		took     time.Duration
	}
	finish := func(rid string) answer {
		t.Helper()
		var a answer
		t0 := time.Now()
		h.until("end of "+rid, 5*time.Minute, func(m map[string]any) bool {
			switch {
			case m["id"] != rid:
			case m["t"] == "res.head":
				a.status = m["status"].(float64)
			case m["t"] == "res.data":
				for _, d := range m["d"].([]any) {
					a.payloads = append(a.payloads, d.(string))
				}
			case m["t"] == "res.end":
				a.reason = m["reason"]
				return true
			}
			return false
		})
		a.took = time.Since(t0)
		return a
	}
	msgs := func(user string) []map[string]any {
		return []map[string]any{{"role": "system", "content": "You are helpful. Reference " + sentinel + "."}, {"role": "user", "content": user + " (" + sentinel + ")"}}
	}
	speed := func(a answer) (tokens int, tps float64) {
		for _, p := range a.payloads {
			var c struct {
				Usage *struct {
					Completion int `json:"completion_tokens"`
				} `json:"usage"`
				Timings *struct {
					PredictedPerSecond float64 `json:"predicted_per_second"`
				} `json:"timings"`
			}
			if json.Unmarshal([]byte(p), &c) == nil {
				if c.Usage != nil {
					tokens = c.Usage.Completion
				}
				if c.Timings != nil && c.Timings.PredictedPerSecond > 0 {
					tps = c.Timings.PredictedPerSecond
				}
			}
		}
		return
	}
	long := func() map[string]any {
		return map[string]any{"messages": msgs("Write a long, detailed story about a lighthouse keeper, at least 600 words."), "max_tokens": 400,
			"temperature": 0, "stream": true, "stream_options": map[string]any{"include_usage": true}}
	}

	// 1. The first load: 32k, one person, drafting on.
	f := load(32768, 1, "on", "int8")
	if f["t"] != "cmd.done" {
		t.Fatalf("load: %v", f)
	}
	r := f["result"].(map[string]any)
	t.Logf("load 1 (32k, 1 person, draft on): %v", r)
	if r["engine"] != "strata" || r["engine_version"] != "0.2.29" || r["cuda_context"] != true {
		t.Fatalf("load result: %v", r)
	}
	stf := lastStatus
	inUse, _ := json.Marshal(stf["settings_in_use"])
	t.Logf("status: engine_id %v, settings_in_use %s", stf["engine_id"], inUse)
	if stf["engine_id"] != "strata" || !strings.Contains(string(inUse), `"draft":"on"`) {
		t.Fatalf("status: %v", stf)
	}
	t.Logf("graphics memory, loaded: %d MiB above the idle %d MiB", gpuUsedMB(t)-baseline, baseline)

	// A streamed answer with usage.
	ans := finish(send(true, long()))
	n, tps := speed(ans)
	if ans.status != 200 || ans.reason != "done" || n == 0 || !strings.Contains(strings.Join(ans.payloads, ""), `"usage"`) {
		t.Fatalf("stream: %v %v %d tokens", ans.status, ans.reason, n)
	}
	t.Logf("stream, draft on: %d tokens, %.1f t/s by Strata's timings, %.1f t/s end to end", n, tps, float64(n)/ans.took.Seconds())
	t.Logf("graphics memory after an answer: %d MiB above idle", gpuUsedMB(t)-baseline)

	// A tool call.
	tool := map[string]any{"messages": msgs("What is the weather in Utrecht? Use the tool."), "max_tokens": 200, "temperature": 0,
		"tools": []map[string]any{{"type": "function", "function": map[string]any{"name": "get_weather", "description": "Weather of a city",
			"parameters": map[string]any{"type": "object", "properties": map[string]any{"city": map[string]any{"type": "string"}}, "required": []string{"city"}}}}}}
	ans = finish(send(false, tool))
	body := strings.Join(ans.payloads, "")
	if ans.status != 200 || !strings.Contains(body, `"tool_calls"`) {
		t.Fatalf("tool call: %v %.400s", ans.status, body)
	}
	var tc struct {
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				ToolCalls []struct {
					Function struct{ Name, Arguments string } `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}
	json.Unmarshal([]byte(body), &tc)
	if len(tc.Choices) == 0 || tc.Choices[0].FinishReason != "tool_calls" || len(tc.Choices[0].Message.ToolCalls) == 0 {
		t.Fatalf("tool call: %.500s", body)
	}
	t.Logf("tool call: finish_reason %s, %s(%s)", tc.Choices[0].FinishReason, tc.Choices[0].Message.ToolCalls[0].Function.Name, tc.Choices[0].Message.ToolCalls[0].Function.Arguments)

	// Over the context: what Strata answers through the relay, as the hub reads it.
	over := map[string]any{"messages": []map[string]any{{"role": "user", "content": strings.Repeat("x ", 40000)}}, "max_tokens": 16}
	ans = finish(send(false, over))
	t.Logf("over the context: HTTP %v, body %s", ans.status, strings.Join(ans.payloads, ""))

	// A cancel while it streams.
	rid := send(true, long())
	h.until("first payload", 2*time.Minute, func(m map[string]any) bool { return m["t"] == "res.data" && m["id"] == rid })
	c0 := time.Now()
	h.send(`{"v":1,"t":"cancel","id":"` + rid + `"}`)
	end := h.until("end of the cancelled request", time.Minute, func(m map[string]any) bool { return m["t"] == "res.end" && m["id"] == rid })
	t.Logf("cancel: res.end %v after %v", end["reason"], time.Since(c0).Round(time.Millisecond))
	if ans := finish(send(false, map[string]any{"messages": msgs("Say yes."), "max_tokens": 8})); ans.status != 200 {
		t.Fatalf("after the cancel: %v", ans.status)
	}

	// Unload: the graphics memory is free and no process is left.
	f = cmd("unload", `{}`)
	if f["t"] != "cmd.done" {
		t.Fatalf("unload: %v", f)
	}
	time.Sleep(time.Second)
	left := gpuUsedMB(t) - baseline
	t.Logf("after the unload: %d MiB above idle; Strata processes left: %v", left, strataProcs(dir, bridge))
	if left > 300 || len(strataProcs(dir, bridge)) > 0 {
		t.Fatalf("the unload left %d MiB or processes %v", left, strataProcs(dir, bridge))
	}

	// 2. A second load: drafting off.
	f = load(32768, 1, "off", "int8")
	if f["t"] != "cmd.done" {
		t.Fatalf("load 2: %v", f)
	}
	t.Logf("load 2 (32k, 1 person, draft off): %v; graphics memory %d MiB above idle", f["result"], gpuUsedMB(t)-baseline)
	ans = finish(send(true, long()))
	n, tps = speed(ans)
	t.Logf("stream, draft off: %d tokens, %.1f t/s by Strata's timings", n, tps)

	// 3. Sharing: two people, 32k between them; drafting asked for, and said to be off, as it is with two slots.
	f = load(32768, 2, "on", "int8")
	if f["t"] != "cmd.done" {
		t.Fatalf("load 3: %v", f)
	}
	stf = lastStatus
	inUse, _ = json.Marshal(stf["settings_in_use"])
	t.Logf("load 3 (32k for 2 people, draft asked): %v; settings_in_use %s; graphics memory %d MiB above idle", f["result"], inUse, gpuUsedMB(t)-baseline)
	if !strings.Contains(string(inUse), `"draft":"off"`) || !strings.Contains(string(inUse), `"parallel":2`) {
		t.Fatalf("settings_in_use does not say what runs: %s", inUse)
	}
	r1, r2 := send(true, long()), send(true, long())
	var a1, a2 answer
	// Both run at once; the reader takes the frames of both.
	got := map[string]*answer{r1: &a1, r2: &a2}
	ended := 0
	t0 = time.Now()
	h.until("both shared answers", 5*time.Minute, func(m map[string]any) bool {
		x := got[fmt.Sprint(m["id"])]
		if x == nil {
			return false
		}
		switch m["t"] {
		case "res.head":
			x.status = m["status"].(float64)
		case "res.data":
			for _, d := range m["d"].([]any) {
				x.payloads = append(x.payloads, d.(string))
			}
		case "res.end":
			x.reason, x.took = m["reason"], time.Since(t0)
			ended++
		}
		return ended == 2
	})
	n1, t1 := speed(a1)
	n2, t2 := speed(a2)
	t.Logf("two at once: %d tokens at %.1f t/s and %d at %.1f t/s, both done in %v", n1, t1, n2, t2, max(a1.took, a2.took).Round(time.Millisecond))
	if a1.status != 200 || a2.status != 200 {
		t.Fatalf("shared answers: %v %v", a1.status, a2.status)
	}
	cmd("unload", `{}`)
	time.Sleep(time.Second)

	// What was left behind: the log, the container's folder, files outside it, connections.
	stopNet()
	after := snapshot(t, dir, modelsDir)
	for p, s := range after {
		if before[p] != s && !strings.HasSuffix(p, "cr-agent-index.json") {
			t.Errorf("written outside the container's folder: %s", p)
		}
	}
	searched, hits := searchFolder(container, sentinel)
	t.Logf("the container's folder: %d files searched for the sentinel, %d hits", searched, len(hits))
	if len(hits) > 0 {
		t.Errorf("the sentinel is in %v", hits)
	}
	text := logs.String()
	if strings.Contains(text, sentinel) {
		t.Errorf("the sentinel reached the agent log")
	}
	if strings.Contains(text, `\\Users\\`) && strings.Contains(text, `"engine output"`) {
		for _, l := range strings.Split(text, "\n") {
			if strings.Contains(l, `"engine output"`) && strings.Contains(l, `\\`) {
				t.Errorf("an engine line with a path reached the log: %s", l)
			}
		}
	}
	for _, l := range strings.Split(text, "\n") {
		if strings.Contains(l, "engine stopped") || strings.Contains(l, "pre-load check, Strata") || strings.Contains(l, "engine healthy") {
			t.Log(l)
		}
	}
}

// snapshot is every file under the folders with its size and modified time.
func snapshot(t *testing.T, dirs ...string) map[string]string {
	out := map[string]string{}
	for _, d := range dirs {
		filepath.WalkDir(d, func(p string, e fs.DirEntry, err error) error {
			if err != nil || e.IsDir() {
				return nil
			}
			if info, err := e.Info(); err == nil {
				out[p] = fmt.Sprintf("%d %d", info.Size(), info.ModTime().UnixNano())
			}
			return nil
		})
	}
	return out
}

// searchFolder looks for s, as UTF-8 and as UTF-16, in every file under dir.
func searchFolder(dir, s string) (int, []string) {
	u16 := utf16.Encode([]rune(s))
	b16 := make([]byte, 0, len(u16)*2)
	for _, c := range u16 {
		b16 = append(b16, byte(c), byte(c>>8))
	}
	n := 0
	var hits []string
	filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return nil
		}
		n++
		b, err := os.ReadFile(p)
		if err == nil && (bytes.Contains(b, []byte(s)) || bytes.Contains(b, b16)) {
			hits = append(hits, p)
		}
		return nil
	})
	return n, hits
}

func gpuUsedMB(t *testing.T) int {
	out, err := exec.Command("nvidia-smi", "--query-gpu=memory.used", "--format=csv,noheader,nounits").Output()
	if err != nil {
		t.Fatal(err)
	}
	n, _ := strconv.Atoi(strings.TrimSpace(strings.Split(string(out), "\n")[0]))
	return n
}

// strataProcs are the running processes whose program lies in the Strata install or is the bridge.
func strataProcs(dir, bridge string) map[uint32]string {
	out := map[uint32]string{}
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return out
	}
	defer windows.CloseHandle(snap)
	var e windows.ProcessEntry32
	e.Size = uint32(unsafe.Sizeof(e))
	for err := windows.Process32First(snap, &e); err == nil; err = windows.Process32Next(snap, &e) {
		h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, e.ProcessID)
		if err != nil {
			continue
		}
		buf := make([]uint16, 1024)
		n := uint32(len(buf))
		if windows.QueryFullProcessImageName(h, 0, &buf[0], &n) == nil {
			p := windows.UTF16ToString(buf[:n])
			if strings.HasPrefix(strings.ToLower(p), strings.ToLower(dir)) || strings.EqualFold(p, bridge) {
				out[e.ProcessID] = p
			}
		}
		windows.CloseHandle(h)
	}
	return out
}

var (
	iphlp      = windows.NewLazySystemDLL("iphlpapi.dll")
	pGetTCP    = iphlp.NewProc("GetExtendedTcpTable")
	pGetUDP    = iphlp.NewProc("GetExtendedUdpTable")
	afInet     = 2
	afInet6    = 23
	tcpAll     = 5 // TCP_TABLE_OWNER_PID_ALL
	udpOwnerID = 1 // UDP_TABLE_OWNER_PID
)

// watchNet samples the TCP and UDP tables every 100 ms for the processes of Strata and the bridge, and fails the test for
// any row with an address other than loopback or the unspecified one. It returns what stops it and reports.
func watchNet(t *testing.T, dir, bridge string) func() {
	stop := make(chan struct{})
	done := make(chan struct{})
	var samples, rows int
	var bad []string
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			case <-time.After(100 * time.Millisecond):
			}
			procs := strataProcs(dir, bridge)
			if len(procs) == 0 {
				continue
			}
			samples++
			for _, row := range netRows() {
				if _, ok := procs[row.pid]; !ok {
					continue
				}
				rows++
				for _, a := range []string{row.local, row.remote} {
					if a != "" && a != "127.0.0.1" && a != "0.0.0.0" && a != "::1" && a != "::" {
						bad = append(bad, fmt.Sprintf("pid %d %s -> %s", row.pid, row.local, row.remote))
					}
				}
			}
		}
	}()
	return func() {
		close(stop)
		<-done
		t.Logf("network: %d samples while Strata ran, %d rows of its processes, %d with another address", samples, rows, len(bad))
		if len(bad) > 0 {
			t.Errorf("Strata's processes used addresses other than loopback: %v", bad[:min(len(bad), 10)])
		}
	}
}

type netRow struct {
	pid           uint32
	local, remote string
}

func netRows() []netRow {
	var out []netRow
	read := func(proc *windows.LazyProc, af, class int, parse func(b []byte)) {
		size := uint32(1 << 16)
		for i := 0; i < 4; i++ {
			b := make([]byte, size)
			r, _, _ := proc.Call(uintptr(unsafe.Pointer(&b[0])), uintptr(unsafe.Pointer(&size)), 0, uintptr(af), uintptr(class), 0)
			if r == 0 {
				parse(b)
				return
			}
			if r != uintptr(windows.ERROR_INSUFFICIENT_BUFFER) {
				return
			}
		}
	}
	ip4 := func(v uint32) string {
		return fmt.Sprintf("%d.%d.%d.%d", byte(v), byte(v>>8), byte(v>>16), byte(v>>24))
	}
	ip6 := func(b []byte) string {
		allZero, loop := true, true
		for i, c := range b {
			if c != 0 {
				allZero = false
			}
			if (i < 15 && c != 0) || (i == 15 && c != 1) {
				loop = false
			}
		}
		switch {
		case allZero:
			return "::"
		case loop:
			return "::1"
		}
		return fmt.Sprintf("%x", b)
	}
	read(pGetTCP, afInet, tcpAll, func(b []byte) {
		n := *(*uint32)(unsafe.Pointer(&b[0]))
		type row struct{ State, LocalAddr, LocalPort, RemoteAddr, RemotePort, PID uint32 }
		for _, r := range unsafe.Slice((*row)(unsafe.Pointer(&b[4])), n) {
			out = append(out, netRow{r.PID, ip4(r.LocalAddr), ip4(r.RemoteAddr)})
		}
	})
	read(pGetTCP, afInet6, tcpAll, func(b []byte) {
		n := *(*uint32)(unsafe.Pointer(&b[0]))
		const size = 56 // MIB_TCP6ROW_OWNER_PID
		for i := uint32(0); i < n; i++ {
			r := b[4+i*size:]
			out = append(out, netRow{*(*uint32)(unsafe.Pointer(&r[52])), ip6(r[0:16]), ip6(r[24:40])})
		}
	})
	read(pGetUDP, afInet, udpOwnerID, func(b []byte) {
		n := *(*uint32)(unsafe.Pointer(&b[0]))
		type row struct{ LocalAddr, LocalPort, PID uint32 }
		for _, r := range unsafe.Slice((*row)(unsafe.Pointer(&b[4])), n) {
			out = append(out, netRow{r.PID, ip4(r.LocalAddr), ""})
		}
	})
	return out
}
