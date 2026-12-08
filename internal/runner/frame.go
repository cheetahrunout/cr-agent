// Package runner is the link between the agent and the engine service of the container (ruling B86, decision 3): a small
// program in the engine container (cmd/crengine) that starts, stops and probes only the binaries of a fixed list, with an
// argument vector the agent built and the runner checked against a closed set of flags. It never runs a shell.
//
// The two talk over a Unix socket in the volume both containers share. Each process the agent starts has a connection of its
// own: the runner kills the process when that connection closes, so when the agent goes, the engine stops (the meaning of
// the Job Object's kill-on-close on Windows).
//
// A frame is one type byte, a big-endian uint32 length and that many bytes. Each side reads only the types it expects, each
// with its own size bound, so neither side allocates more than a frame's bound for anything the other sends. The agent treats
// everything from the engine container as untrusted: a model can take over the engine, and the engine shares that container.
package runner

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// Frame types. The agent sends Start, GPUs and Kill; the runner answers with Started, Output, Exit, Failed and GPUList.
const (
	TypeStart   byte = 'S' // agent: start a process (StartRequest)
	TypeGPUs    byte = 'G' // agent: run the fixed nvidia-smi query; no payload
	TypeKill    byte = 'K' // agent: stop the process of this connection; no payload
	TypeStarted byte = 'P' // runner: the process runs (Started)
	TypeOutput  byte = 'O' // runner: a chunk of the process's stdout and stderr, as it came
	TypeExit    byte = 'X' // runner: the process ended (Exit); the last frame of a connection
	TypeFailed  byte = 'E' // runner: the request was refused or failed (Failed); the last frame of a connection
	TypeGPUList byte = 'Q' // runner: nvidia-smi's CSV output
)

// Bounds of a frame's payload.
const (
	MaxRequest = 16 << 10 // a start request: about 40 arguments of bounded length
	MaxChunk   = 16 << 10 // one chunk of output, and the GPU list
	MaxSmall   = 1 << 10  // Started, Exit and Failed
	headerSize = 5
)

// ErrBadFrame is a frame of a type the reader does not expect here, or one larger than its bound, or a payload that does not
// decode exactly.
var ErrBadFrame = errors.New("runner: bad frame")

// Limits says which frame types a reader accepts, and how large each may be.
type Limits map[byte]int

// What the runner reads from the agent, and what the agent reads from the runner.
var (
	RequestLimits = Limits{TypeStart: MaxRequest, TypeGPUs: 0, TypeKill: 0}
	StartLimits   = Limits{TypeStarted: MaxSmall, TypeFailed: MaxSmall}
	RunLimits     = Limits{TypeOutput: MaxChunk, TypeExit: MaxSmall}
	GPULimits     = Limits{TypeGPUList: MaxChunk, TypeFailed: MaxSmall}
)

// Frame is one frame read.
type Frame struct {
	Type    byte
	Payload []byte
}

// WriteFrame writes one frame. It refuses a payload over the largest bound of any type.
func WriteFrame(w io.Writer, typ byte, payload []byte) error {
	if len(payload) > MaxRequest {
		return fmt.Errorf("runner: frame of %d bytes is too large", len(payload))
	}
	buf := make([]byte, headerSize+len(payload))
	buf[0] = typ
	binary.BigEndian.PutUint32(buf[1:headerSize], uint32(len(payload)))
	copy(buf[headerSize:], payload)
	_, err := w.Write(buf)
	return err
}

// WriteJSON writes a frame whose payload is v as JSON.
func WriteJSON(w io.Writer, typ byte, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return WriteFrame(w, typ, b)
}

// ReadFrame reads one frame of a type lim accepts and at most its bound. The length is checked before anything is
// allocated. io.EOF is returned only when the stream ended cleanly before a frame began.
func ReadFrame(r io.Reader, lim Limits) (Frame, error) {
	var h [headerSize]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		if errors.Is(err, io.ErrUnexpectedEOF) {
			return Frame{}, ErrBadFrame
		}
		return Frame{}, err
	}
	max, ok := lim[h[0]]
	if !ok {
		return Frame{}, fmt.Errorf("%w: type %q not expected here", ErrBadFrame, h[0])
	}
	n := binary.BigEndian.Uint32(h[1:])
	if uint64(n) > uint64(max) {
		return Frame{}, fmt.Errorf("%w: %d bytes for type %q, at most %d", ErrBadFrame, n, h[0], max)
	}
	f := Frame{Type: h[0], Payload: make([]byte, n)}
	if _, err := io.ReadFull(r, f.Payload); err != nil {
		return Frame{}, ErrBadFrame
	}
	return f, nil
}

// DecodeStrict decodes a frame's JSON payload into v: unknown fields and trailing data are refused.
func DecodeStrict(b []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("%w: %v", ErrBadFrame, err)
	}
	if dec.More() {
		return fmt.Errorf("%w: trailing data", ErrBadFrame)
	}
	if _, err := dec.Token(); err != io.EOF {
		return fmt.Errorf("%w: trailing data", ErrBadFrame)
	}
	return nil
}

// StartRequest asks the runner to start a binary of its list. Bin is a name from that list, never a path; Args is the argument
// vector the agent built, checked again by the runner; GPU is "" or "all" for every card, or "0".."7" for one.
type StartRequest struct {
	Bin  string   `json:"bin"`
	Args []string `json:"args"`
	GPU  string   `json:"gpu,omitempty"`
}

// Started says the process runs. PID is in the engine container's own process namespace: for the log only.
type Started struct {
	PID int `json:"pid"`
}

// Exit is how the process ended: its exit code, or 128 plus the signal that ended it.
type Exit struct {
	Code int `json:"code"`
}

// Failed is a refusal or a failure, in the runner's own words. The agent logs it shortened and never shows it to the hub.
type Failed struct {
	Error string `json:"error"`
}
