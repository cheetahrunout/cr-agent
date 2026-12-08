//go:build debug

package main

// The container scenario (ruling B86), for the local proof of the full container host on the owner's PC: fakehub runs inside
// the debug agent container, where a debug build accepts a hub on 127.0.0.1, and plays the hub's load and req against the
// agent, which starts llama-server in the engine container through the runner:
//
//	hello (runtime container, image) → welcome 1.1 → load the first ready model → a streamed chat → a stream cancelled after
//	the first tokens → update (answered update_by_host) → unload
//
// With -hold it stops after the first chat and keeps the model loaded and the socket open, for the check that the engine stops
// when the agent's container is killed.

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"time"

	"github.com/coder/websocket"
)

func containerScenario(ctx context.Context, c *websocket.Conn, a scriptArgs, hold bool) int {
	h := &conn{ctx: ctx, c: c}
	hello, err := h.read(10 * time.Second)
	if err != nil || hello["t"] != "hello" {
		log.Printf("FAIL: first frame %v %v", hello, err)
		return 1
	}
	hwj, _ := json.Marshal(hello["hardware"])
	imj, _ := json.Marshal(hello["image"])
	log.Printf("hello: agent %v proto %v runtime %v image %s engine %v", hello["agent_version"], hello["proto"], hello["runtime"], imj, hello["engine"])
	log.Printf("hello hardware: %s", hwj)
	if hello["runtime"] != "container" {
		log.Printf("FAIL: hello does not say runtime container")
		return 1
	}
	h.send(`{"v":1,"t":"welcome","proto":"1.1","mode":"normal","ping_interval_s":25,"limits":{},"hub_version":"fake"}`)
	model := a.modelID
	if ms, _ := hello["models"].([]any); model == "" || modelState(hello, model) == "" {
		model = ""
		for _, x := range ms {
			if m := x.(map[string]any); m["state"] == "ready" {
				model = m["model_id"].(string)
				break
			}
		}
	}
	if model == "" {
		log.Printf("FAIL: no ready model in hello: add one with cragent models add first")
		return 1
	}
	t0 := time.Now()
	id := h.cmd("load", fmt.Sprintf(`{"model_id":%q,"settings":{"ctx":%d,"gpu_layers":"all","threads":%d,"kv_type":"f16","flash_attn":"on","parallel":1}}`,
		model, a.ctx, a.threads))
	f, ok := h.until("load", 10*time.Minute, func(f frame) {
		if f["t"] == "status" {
			log.Printf("status: engine=%v model=%v error=%v", f["engine"], f["model_id"], f["engine_error"])
		}
	}, doneOf(id))
	if !ok || f["t"] != "cmd.done" {
		log.Printf("FAIL: load of %s: %v", model, f)
		return 1
	}
	log.Printf("load of %s done in %v: %v", model, time.Since(t0).Round(time.Millisecond), f["result"])

	rid := h.id("r")
	t0 = time.Now()
	h.send(`{"v":1,"t":"req","id":"` + rid + `","path":"/v1/chat/completions","stream":true,"body":{"messages":[{"role":"user","content":"Count from 1 to 30, one number per line."}],"stream":true,"max_tokens":160,"temperature":0}}`)
	var first time.Time
	n := 0
	var text []byte
	f, ok = h.until("answer", 5*time.Minute, func(f frame) {
		if f["t"] == "res.data" && f["id"] == rid {
			if first.IsZero() {
				first = time.Now()
			}
			d, _ := f["d"].([]any)
			n += len(d)
			for _, x := range d {
				if s, ok := x.(string); ok && len(text) < 4096 {
					text = append(text, s...)
				}
			}
		}
	}, func(f frame) bool { return f["t"] == "res.end" && f["id"] == rid })
	if !ok || f["reason"] != "done" || n < 5 {
		log.Printf("FAIL: answer: %v after %d payloads", f, n)
		return 1
	}
	log.Printf("streamed chat: first payload after %v, %d payloads in %v (about %.0f payloads/s)", first.Sub(t0).Round(time.Millisecond), n,
		time.Since(first).Round(time.Millisecond), float64(n)/time.Since(first).Seconds())
	if hold {
		log.Printf("HOLD: the model stays loaded; kill the agent container now")
		<-ctx.Done()
		return 0
	}

	rid = h.id("r")
	h.send(`{"v":1,"t":"req","id":"` + rid + `","path":"/v1/chat/completions","stream":true,"body":{"messages":[{"role":"user","content":"Write a long story about a lighthouse keeper."}],"stream":true,"max_tokens":2000,"temperature":0.7}}`)
	var cancelAt time.Time
	after := 0
	f, ok = h.until("cancelled stream", 2*time.Minute, func(f frame) {
		if f["t"] != "res.data" || f["id"] != rid {
			return
		}
		if !cancelAt.IsZero() {
			after++
			return
		}
		time.Sleep(a.cancelAfter) // tokens are streaming: cancel a moment after the first one
		cancelAt = time.Now()
		h.send(`{"v":1,"t":"cancel","id":"` + rid + `"}`)
	}, func(f frame) bool { return f["t"] == "res.end" && f["id"] == rid })
	if !ok || cancelAt.IsZero() || f["reason"] != "cancelled" {
		log.Printf("FAIL: stream/cancel (end %v)", f)
		return 1
	}
	log.Printf("cancel -> res.end{cancelled} in %v; %d payloads after the cancel", time.Since(cancelAt).Round(time.Millisecond), after)

	uid := h.cmd("update", `{"version":"0.3.0"}`)
	f, ok = h.until("update", 30*time.Second, nil, doneOf(uid))
	if !ok || f["t"] != "cmd.err" || f["code"] != "update_by_host" {
		log.Printf("FAIL: update: %v", f)
		return 1
	}
	log.Printf("update -> cmd.err %v: %v", f["code"], f["message"])

	id = h.cmd("unload", `{}`)
	unloaded := false
	if _, ok = h.until("unload", time.Minute, func(f frame) {
		if f["t"] == "status" && f["engine"] == "unloaded" {
			unloaded = true
		}
	}, doneOf(id)); !ok {
		return 1
	}
	if !unloaded {
		if _, ok = h.until("unloaded status", 30*time.Second, nil, func(f frame) bool { return f["t"] == "status" && f["engine"] == "unloaded" }); !ok {
			log.Printf("FAIL: no unloaded status")
			return 1
		}
	}
	log.Printf("unloaded")
	c.Close(websocket.StatusNormalClosure, "")
	log.Printf("PASS")
	return 0
}
