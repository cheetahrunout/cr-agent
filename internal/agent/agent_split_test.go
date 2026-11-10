package agent

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cheetahrunout/cr-agent/internal/gguf/gguftest"
)

// A set whose first part holds only the metadata: the pre-load check counts the weights of every part,
// and the first load's hash is reported to the hub while it runs.
func TestSplitSetFitCountsEveryPart(t *testing.T) {
	// The compute buffer, the reserve and the cache need about 770 MiB; the weights are 48 MiB more.
	w := newWorldWith(t, func(c *Config) {
		c.GPUFree = func(context.Context) (int64, error) { return 800 << 20, nil }
	})
	f := gguftest.Default()
	f.Vocab, f.DataBytes = 101, 8<<20
	parts := gguftest.BuildSplit(f, 3, true)
	files := map[string][]byte{}
	var names []string
	for i, p := range parts {
		n := fmt.Sprintf("UD-IQ1_M/Big-UD-IQ1_M-%05d-of-00003.gguf", i+1)
		files[n] = p
		names = append(names, `"`+n+`"`)
	}
	w.hf.AddRepo("unsloth/Big-GGUF", commitA, false, files)
	h, _ := w.connect()
	h.send(`{"v":1,"t":"cmd","id":"c-01JCKZ3Q9X8YB7N6M5P4R3S2T3","op":"download","args":{"model_id":"big-ud-iq1_m","repo":"unsloth/Big-GGUF","commit":"` + commitA + `","files":[` + strings.Join(names, ",") + `],"kind":"gguf"}}`)
	h.until("download", 15*time.Second, func(m map[string]any) bool { return m["t"] == "cmd.done" || m["t"] == "cmd.err" })

	h.send(`{"v":1,"t":"cmd","id":"c-01JCKZ3Q9X8YB7N6M5P4R3S2T4","op":"load","args":{"model_id":"big-ud-iq1_m","settings":{"ctx":4096,"gpu_layers":"all","threads":4,"kv_type":"f16","flash_attn":"on"}}}`)
	p := h.until("hash progress", 5*time.Second, func(m map[string]any) bool { return m["t"] == "cmd.progress" || m["t"] == "cmd.err" || m["t"] == "cmd.done" })
	if p["t"] != "cmd.progress" || p["id"] != "c-01JCKZ3Q9X8YB7N6M5P4R3S2T4" || p["state"] != "running" || p["bytes_total"] == nil {
		t.Fatalf("first answer to the load %v", p)
	}
	e := h.until("refusal", 5*time.Second, func(m map[string]any) bool { return m["t"] == "cmd.err" || m["t"] == "cmd.done" })
	if e["code"] != "insufficient_vram" || e["free_mb"].(float64) != 800 || e["need_mb"].(float64) <= 800 {
		t.Fatalf("a set whose weights do not fit: %v", e)
	}
	w.mu.Lock()
	n := len(w.started)
	w.mu.Unlock()
	if n != 0 {
		t.Fatal("the engine was started for a set that does not fit")
	}
}
