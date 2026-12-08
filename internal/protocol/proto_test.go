package protocol

import "testing"

func TestProtoAtLeast(t *testing.T) {
	for p, want := range map[string]bool{"1.1": true, "1.2": true, "1.10": true, "2.0": true, "1.0": false, "0.9": false, "": false, "1": false, "1.1.0": false, "x.y": false, " 1.1": false} {
		if got := ProtoAtLeast(p, 1, 1); got != want {
			t.Errorf("%q: %v", p, got)
		}
	}
}
