package status

import (
	"strings"
	"testing"

	"github.com/cheetahrunout/cr-agent/internal/link"
	"github.com/cheetahrunout/cr-agent/internal/protocol"
)

func TestConnectorLine(t *testing.T) {
	base := Input{Paired: true, Link: link.PhaseConnected, Mode: "normal", Server: "127.0.0.1:8080", ServerAnswers: true}
	for _, c := range []struct {
		change func(*Input)
		text   string
		icon   Icon
	}{
		{func(*Input) {}, "Connected · own server at 127.0.0.1:8080 · no model loaded", IconGreen},
		{func(in *Input) { in.Engine = protocol.EngineLoaded }, "Connected · own server at 127.0.0.1:8080 · sharing", IconGreen},
		{func(in *Input) { in.Engine = protocol.EngineLoading }, "Connected · own server at 127.0.0.1:8080 · loading a model", IconAmber},
		{func(in *Input) { in.Inflight = 2 }, "Connected · own server at 127.0.0.1:8080 · in use", IconAmber},
		{func(in *Input) { in.ServerAnswers = false }, "Connected · own server at 127.0.0.1:8080 · not answering", IconGreyBang},
		{func(in *Input) { in.HubTooOld = true }, "Connected · the hub is too old for own server at 127.0.0.1:8080", IconGreyBang},
		{func(in *Input) { in.Paused = true }, "Paused · not sharing", IconGrey},
		{func(in *Input) { in.Link = link.PhaseDown }, "Reconnecting…", IconRing},
	} {
		in := base
		c.change(&in)
		if text, icon := Line(in); text != c.text || icon != c.icon {
			t.Errorf("%q %v, want %q %v", text, icon, c.text, c.icon)
		}
	}
	// A managed agent's line has no word of it.
	if text, _ := Line(Input{Paired: true, Link: link.PhaseConnected, Mode: "normal"}); strings.Contains(text, "own server") {
		t.Fatal(text)
	}
}
