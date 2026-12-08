//go:build windows

package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/cheetahrunout/cr-agent/internal/hf"
	"github.com/cheetahrunout/cr-agent/internal/hw"
	"github.com/cheetahrunout/cr-agent/internal/link"
	"github.com/cheetahrunout/cr-agent/internal/models"
	"github.com/cheetahrunout/cr-agent/internal/store"
	"github.com/cheetahrunout/cr-agent/internal/supervisor"
)

// TestDraftReal is drafting ahead on the real llama.cpp in its AppContainer, through the agent: inspect says which model has
// draft layers, a model without them is refused before the engine starts, and one with them drafts with --spec-type
// draft-mtp, with one person and with four; the engine's drafting lines stay out of the agent log. It needs the engine and a
// folder holding a model with NextN layers and one without (the folder is granted to the sandbox: give it one of your own):
//
//	CRAGENT_ENGINE_DIR=<llama.cpp b13056> CRAGENT_TEST_MTP_MODELS=<folder> go test -timeout 60m -v -run TestDraftReal ./internal/agent
func TestDraftReal(t *testing.T) {
	engineDir, folder := os.Getenv("CRAGENT_ENGINE_DIR"), os.Getenv("CRAGENT_TEST_MTP_MODELS")
	if engineDir == "" || folder == "" {
		t.Skip("CRAGENT_ENGINE_DIR and CRAGENT_TEST_MTP_MODELS not set")
	}
	home := t.TempDir()
	supervisor.ScopeContainer(home)
	t.Cleanup(func() { supervisor.DeleteContainer() })
	st, _ := store.Open(home)
	logs := &syncBuffer{}
	log := slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	hfc, _ := hf.New(hf.Options{})
	mm, err := models.New(models.Options{Store: st, Dir: folder, HF: hfc, Log: log})
	if err != nil {
		t.Fatal(err)
	}
	res := mm.Import(context.Background(), mm.Scan().Found, nil)
	ids := map[string]models.ImportResult{}
	for _, r := range res {
		if r.Err != "" {
			t.Fatalf("import %+v", r)
		}
		ids[r.Key] = r
	}
	var withID, withoutID string
	for k, r := range ids {
		if strings.Contains(k, "27B") {
			withID = r.ModelID
		} else {
			withoutID = r.ModelID
		}
	}
	sys, _ := hw.QuerySystem(home)
	a := New(Config{Version: "0.2.9", LlamaTag: "b13056", LogicalCores: 16, Log: log, EngineDir: engineDir, Models: mm, Store: st,
		RAMTotal: int64(sys.RAMTotalMB) << 20, ModelGrant: func() string { return folder },
		GPUFree: func(ctx context.Context) (int64, error) { return hw.GPUFree(ctx, -1) },
		GPUInUse: func(ctx context.Context, pid uint32) (bool, error) {
			pids, err := hw.ComputePIDs(ctx)
			return pids[pid], err
		}})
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
	n := 0
	cmd := func(op, args string) map[string]any {
		n++
		id := fmt.Sprintf("c-01JCKZ3Q9X8YB7N6M5P4R3S%03d", n)
		h.send(fmt.Sprintf(`{"v":1,"t":"cmd","id":%q,"op":%q,"args":%s}`, id, op, args))
		return h.until(op, 10*time.Minute, func(m map[string]any) bool { return m["id"] == id && (m["t"] == "cmd.done" || m["t"] == "cmd.err") })
	}
	for _, m := range hello["models"].([]any) {
		lm := m.(map[string]any)
		f := lm["files"].([]any)[0].(map[string]any)
		r := cmd("inspect", fmt.Sprintf(`{"repo":%q,"commit":%q,"file":%q}`, lm["repo"], lm["commit"], f["path"]))
		t.Logf("inspect %s: nextn_layers %v", lm["model_id"], r["result"].(map[string]any)["nextn_layers"])
	}
	load := func(id string, people int, draft, kv string) map[string]any {
		return cmd("load", fmt.Sprintf(`{"model_id":%q,"settings":{"ctx":32768,"gpu_layers":"all","threads":8,"kv_type":%q,"flash_attn":"on","parallel":%d,"draft":%q}}`, id, kv, people, draft))
	}
	spawned := strings.Count(logs.String(), `"engine spawned"`)
	if f := load(withoutID, 1, "on", "f16"); f["t"] != "cmd.err" || f["field"] != "draft" {
		t.Fatalf("a model without draft layers: %v", f)
	} else {
		t.Logf("refused: %v %v %q", f["code"], f["field"], f["message"])
	}
	if strings.Count(logs.String(), `"engine spawned"`) != spawned {
		t.Fatal("the engine was started for a model without draft layers")
	}
	ask := func() (tps float64, drafted, accepted float64) {
		b, _ := json.Marshal(map[string]any{"messages": []map[string]any{{"role": "user", "content": "Write a long, detailed story about a lighthouse keeper."}},
			"max_tokens": 256, "temperature": 0})
		rid := fmt.Sprintf("r-01JCKZ3Q9X8YB7N6M5P4R3S%03d", n+100)
		n++
		h.send(fmt.Sprintf(`{"v":1,"t":"req","id":%q,"path":"/v1/chat/completions","stream":false,"body":%s}`, rid, b))
		var body strings.Builder
		h.until("answer", 5*time.Minute, func(m map[string]any) bool {
			if m["id"] == rid && m["t"] == "res.data" {
				for _, d := range m["d"].([]any) {
					body.WriteString(d.(string))
				}
			}
			return m["id"] == rid && m["t"] == "res.end"
		})
		var r struct {
			Timings map[string]float64 `json:"timings"`
		}
		json.Unmarshal([]byte(body.String()), &r)
		return r.Timings["predicted_per_second"], r.Timings["draft_n"], r.Timings["draft_n_accepted"]
	}
	idle := gpuUsedMB(t)
	for _, c := range []struct {
		people int
		draft  string
		kv     string
	}{{1, "off", "f16"}, {1, "on", "f16"}, {4, "on", "f16"}, {1, "on", "q8_0"}} {
		f := load(withID, c.people, c.draft, c.kv)
		if f["t"] != "cmd.done" {
			t.Fatalf("load %+v: %v", c, f)
		}
		mem := gpuUsedMB(t) - idle
		var runs []string
		for i := 0; i < 3; i++ {
			tps, dn, da := ask()
			runs = append(runs, fmt.Sprintf("%.1f t/s (%0.f of %0.f drafts kept)", tps, da, dn))
		}
		t.Logf("%d people, draft %s, %s cache: load %v ms, %d MiB above idle; %s", c.people, c.draft, c.kv, f["result"].(map[string]any)["start_ms"], mem, strings.Join(runs, ", "))
		cmd("unload", `{}`)
		time.Sleep(time.Second)
	}
	text := logs.String()
	for _, bad := range []string{"creating MTP draft context", "draft acceptance", "target model"} {
		if strings.Contains(text, bad) {
			t.Errorf("the engine's drafting line %q reached the agent log", bad)
		}
	}
	for _, l := range strings.Split(text, "\n") {
		if strings.Contains(l, `"pre-load check"`) {
			t.Log(l)
		}
	}
	_ = io.Discard
}
