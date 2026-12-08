package agent

import (
	"testing"
	"time"

	"github.com/cheetahrunout/cr-agent/internal/protocol"
)

const testImageDigest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// In a container, hello says so with the image the compose file names, and the hub's update is answered update_by_host,
// also while the hub says an update is required. Nothing is installed: there is no updater in a container.
func TestContainerHelloAndUpdateByHost(t *testing.T) {
	w := newWorldWith(t, func(c *Config) {
		c.Runtime = protocol.RuntimeContainer
		c.Image = func() *protocol.ImageInfo {
			return &protocol.ImageInfo{Digest: testImageDigest, Version: "0.2.9", Verified: true}
		}
	})
	h, hello := w.connect()
	img, _ := hello["image"].(map[string]any)
	if hello["runtime"] != "container" || hello["proto"] != "1.1" || img["digest"] != testImageDigest || img["verified"] != true {
		t.Fatalf("hello %v", hello)
	}
	if _, ok := hello["mode"]; ok {
		t.Fatalf("a managed agent in a container said a mode: %v", hello["mode"])
	}
	h.send(updateCmd("c-01JCKZ3Q9X8YB7N6M5P4R3S2T1", "0.3.0"))
	e := h.until("update answer", 5*time.Second, func(m map[string]any) bool { return m["t"] == "cmd.err" || m["t"] == "cmd.done" })
	if e["t"] != "cmd.err" || e["code"] != protocol.ErrUpdateByHost {
		t.Fatalf("update: %v", e)
	}
}

func TestContainerUpdateRequired(t *testing.T) {
	w := newWorldWith(t, func(c *Config) { c.Runtime = protocol.RuntimeContainer })
	if _, err := w.a.PairWith(t.Context(), w.hubURL, "K7M29QWDX3", nil, nil); err != nil {
		t.Fatal(err)
	}
	var h *hub
	select {
	case h = <-w.hubs:
	case <-time.After(5 * time.Second):
		t.Fatal("agent did not connect")
	}
	hello := h.next("hello", 2*time.Second)
	if _, ok := hello["image"]; ok {
		t.Fatalf("no image was configured, yet hello has one: %v", hello["image"])
	}
	h.send(`{"v":1,"t":"welcome","proto":"1.1","mode":"update_required","ping_interval_s":25,"limits":{}}`)
	h.send(updateCmd("c-01JCKZ3Q9X8YB7N6M5P4R3S2T2", "0.3.0"))
	e := h.until("update answer", 5*time.Second, func(m map[string]any) bool { return m["t"] == "cmd.err" || m["t"] == "cmd.done" })
	if e["code"] != protocol.ErrUpdateByHost {
		t.Fatalf("update required, update: %v", e)
	}
	// Anything else is still refused while an update is required.
	h.send(`{"v":1,"t":"cmd","id":"c-01JCKZ3Q9X8YB7N6M5P4R3S2T3","op":"unload","args":{}}`)
	e = h.until("unload answer", 5*time.Second, func(m map[string]any) bool { return m["t"] == "cmd.err" || m["t"] == "cmd.done" })
	if e["code"] != protocol.ErrUnsupported {
		t.Fatalf("unload while update required: %v", e)
	}
}

// A native agent's hello is unchanged: proto 1.0, no runtime, no image.
func TestNativeHelloUnchanged(t *testing.T) {
	w := newWorldWith(t, func(c *Config) {
		c.Image = func() *protocol.ImageInfo { return &protocol.ImageInfo{Digest: testImageDigest, Version: "0.2.9"} }
	})
	_, hello := w.connect()
	for _, k := range []string{"runtime", "image", "mode"} {
		if _, ok := hello[k]; ok {
			t.Errorf("native hello has %s", k)
		}
	}
	if hello["proto"] != "1.0" {
		t.Fatalf("proto %v", hello["proto"])
	}
}
