package runner

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"strings"
	"testing"
)

func frame(typ byte, payload string) []byte {
	var b bytes.Buffer
	if err := WriteFrame(&b, typ, []byte(payload)); err != nil {
		panic(err)
	}
	return b.Bytes()
}

func TestReadFrameBounds(t *testing.T) {
	// A length over the type's bound is refused before anything is allocated for it.
	h := []byte{TypeOutput, 0, 0, 0, 0}
	binary.BigEndian.PutUint32(h[1:], MaxChunk+1)
	if _, err := ReadFrame(bytes.NewReader(h), RunLimits); !errors.Is(err, ErrBadFrame) {
		t.Fatalf("oversized output: %v", err)
	}
	binary.BigEndian.PutUint32(h[1:], 0xFFFFFFFF)
	if _, err := ReadFrame(bytes.NewReader(h), RunLimits); !errors.Is(err, ErrBadFrame) {
		t.Fatalf("4 GiB output: %v", err)
	}
	// A type the reader does not expect here.
	if _, err := ReadFrame(bytes.NewReader(frame(TypeGPUList, "x")), RunLimits); !errors.Is(err, ErrBadFrame) {
		t.Fatalf("gpu list while running: %v", err)
	}
	if _, err := ReadFrame(bytes.NewReader(frame(TypeStart, "{}")), RunLimits); !errors.Is(err, ErrBadFrame) {
		t.Fatalf("a request from the runner: %v", err)
	}
	// Kill takes no payload.
	if _, err := ReadFrame(bytes.NewReader(frame(TypeKill, "x")), RequestLimits); !errors.Is(err, ErrBadFrame) {
		t.Fatalf("kill with a payload: %v", err)
	}
	// A cut frame.
	b := frame(TypeOutput, "hello")
	if _, err := ReadFrame(bytes.NewReader(b[:7]), RunLimits); !errors.Is(err, ErrBadFrame) {
		t.Fatalf("cut frame: %v", err)
	}
	if _, err := ReadFrame(bytes.NewReader(b[:3]), RunLimits); !errors.Is(err, ErrBadFrame) {
		t.Fatalf("cut header: %v", err)
	}
	// A clean end before a frame is io.EOF.
	if _, err := ReadFrame(bytes.NewReader(nil), RunLimits); err != io.EOF {
		t.Fatalf("clean end: %v", err)
	}
	f, err := ReadFrame(bytes.NewReader(b), RunLimits)
	if err != nil || f.Type != TypeOutput || string(f.Payload) != "hello" {
		t.Fatalf("good frame: %v %q", err, f.Payload)
	}
}

func TestDecodeStrict(t *testing.T) {
	var x Exit
	for _, bad := range []string{`{"code":1,"extra":2}`, `{"code":1}{}`, `{"code":"1"}`, `[]`, ``, `{"code":1} x`} {
		if err := DecodeStrict([]byte(bad), &x); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	if err := DecodeStrict([]byte(` {"code":3} `), &x); err != nil || x.Code != 3 {
		t.Fatalf("good: %v %d", err, x.Code)
	}
}

func TestPumpAndStarted(t *testing.T) {
	in := append(append(frame(TypeOutput, "line one\n"), frame(TypeOutput, "line two\n")...), frame(TypeExit, `{"code":137}`)...)
	var out bytes.Buffer
	code, err := pump(bytes.NewReader(in), &out)
	if err != nil || code != 137 || out.String() != "line one\nline two\n" {
		t.Fatalf("pump: %v %d %q", err, code, out.String())
	}
	// Anything out of order ends it: a second start answer, a GPU list, an exit code out of range, a stream that stops.
	for _, bad := range [][]byte{
		frame(TypeStarted, `{"pid":1}`),
		frame(TypeGPUList, "a"),
		frame(TypeExit, `{"code":99999}`),
		frame(TypeExit, `{"code":1,"why":"x"}`),
		frame(TypeOutput, "x"),
	} {
		if code, err := pump(bytes.NewReader(bad), io.Discard); err == nil || code != ErrUnknownExit {
			t.Errorf("pump accepted %q: %d %v", bad, code, err)
		}
	}
	if pid, err := readStarted(bytes.NewReader(frame(TypeStarted, `{"pid":42}`))); err != nil || pid != 42 {
		t.Fatalf("started: %d %v", pid, err)
	}
	_, err = readStarted(bytes.NewReader(frame(TypeFailed, `{"error":"no\u001b[31m way"}`)))
	var re *RefusedError
	if !errors.As(err, &re) || strings.ContainsRune(re.Why, 0x1b) {
		t.Fatalf("refusal: %v", err)
	}
	if _, err := readStarted(bytes.NewReader(frame(TypeStarted, `{"pid":-5}`))); err == nil {
		t.Fatal("negative pid accepted")
	}
	if _, err := readStarted(bytes.NewReader(frame(TypeOutput, `x`))); err == nil {
		t.Fatal("output before started accepted")
	}
}

// FuzzAgentSide feeds anything to the agent's readers of the runner's frames: they must neither panic nor pass on more than
// the input held, and must end.
func FuzzAgentSide(f *testing.F) {
	f.Add(append(frame(TypeOutput, "x\n"), frame(TypeExit, `{"code":0}`)...))
	f.Add(frame(TypeStarted, `{"pid":7}`))
	f.Add(frame(TypeFailed, `{"error":"refused"}`))
	f.Add(frame(TypeGPUList, "NVIDIA GeForce RTX 5090, 32607, 2100, 621.14\n"))
	f.Add([]byte{TypeOutput, 0xff, 0xff, 0xff, 0xff})
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, b []byte) {
		var out bytes.Buffer
		_, _ = pump(bytes.NewReader(b), &out)
		if out.Len() > len(b) {
			t.Fatalf("passed on %d bytes from %d", out.Len(), len(b))
		}
		_, _ = readStarted(bytes.NewReader(b))
		if g, err := readGPUs(bytes.NewReader(b)); err == nil && len(g) > MaxChunk {
			t.Fatalf("gpu list of %d bytes", len(g))
		}
	})
}

// FuzzRunnerSide feeds anything to what the runner reads from a connection: the request frame and the start request inside.
func FuzzRunnerSide(f *testing.F) {
	f.Add(frame(TypeStart, `{"bin":"llama-server","args":["--version"]}`))
	f.Add(frame(TypeGPUs, ""))
	f.Add(frame(TypeKill, ""))
	f.Fuzz(func(t *testing.T, b []byte) {
		fr, err := ReadFrame(bytes.NewReader(b), RequestLimits)
		if err != nil {
			return
		}
		if fr.Type == TypeStart {
			var r StartRequest
			if DecodeStrict(fr.Payload, &r) == nil {
				p := Policy{EngineDir: t.TempDir(), ModelsDir: t.TempDir(), SocketDir: t.TempDir()}
				_, _ = p.Check(r)
			}
		}
	})
}
