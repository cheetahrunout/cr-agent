// Package gguftest builds small, valid GGUF files for tests.
package gguftest

import (
	"bytes"
	"encoding/binary"
	"strconv"
)

// File describes a tiny model.
type File struct {
	Arch       string
	Blocks     int
	Ctx        int
	Vocab      int
	Template   bool
	SplitCount int
	DataBytes  int  // bytes of fake weights per tensor
	NoHeads    bool // no attention head counts in the header: the fit check's unknown layout
	// TokenizerModel and Pre are tokenizer.ggml.model and tokenizer.ggml.pre, left out when "".
	TokenizerModel string
	Pre            string
}

// Default is a 2-block "llama" model.
func Default() File {
	return File{Arch: "llama", Blocks: 2, Ctx: 8192, Vocab: 100, Template: true, DataBytes: 64}
}

type w struct{ bytes.Buffer }

func (b *w) u32(v uint32) { binary.Write(b, binary.LittleEndian, v) }
func (b *w) u64(v uint64) { binary.Write(b, binary.LittleEndian, v) }
func (b *w) str(s string) { b.u64(uint64(len(s))); b.WriteString(s) }
func (b *w) kvU32(k string, v uint32) {
	b.str(k)
	b.u32(4)
	b.u32(v)
}
func (b *w) kvU16(k string, v uint16) {
	b.str(k)
	b.u32(2)
	binary.Write(b, binary.LittleEndian, v)
}
func (b *w) kvStr(k, v string) {
	b.str(k)
	b.u32(8)
	b.str(v)
}

// Names are the tensors of the model, in file order.
func Names(f File) []string {
	names := []string{"token_embd.weight"}
	for i := 0; i < f.Blocks; i++ {
		n := strconv.Itoa(i)
		names = append(names, "blk."+n+".attn_q.weight", "blk."+n+".ffn_up.weight")
	}
	return append(names, "output.weight")
}

// modelKVs writes the model's own keys and returns how many it wrote.
func modelKVs(b *w, f File) int {
	n := 0
	b.kvStr("general.architecture", f.Arch)
	b.kvStr("general.name", "tiny test model")
	b.kvU32("general.file_type", 15) // Q4_K_M
	b.kvU32(f.Arch+".block_count", uint32(f.Blocks))
	b.kvU32(f.Arch+".context_length", uint32(f.Ctx))
	b.kvU32(f.Arch+".embedding_length", 64)
	n += 6
	if !f.NoHeads {
		b.kvU32(f.Arch+".attention.head_count", 4)
		b.kvU32(f.Arch+".attention.head_count_kv", 2)
		n += 2
	}
	b.str("tokenizer.ggml.tokens")
	b.u32(9) // array
	b.u32(8) // of strings
	b.u64(uint64(f.Vocab))
	for i := 0; i < f.Vocab; i++ {
		b.str("tok")
	}
	n++
	if f.Template {
		b.kvStr("tokenizer.chat_template", "{{ messages }}")
		n++
	}
	if f.TokenizerModel != "" {
		b.kvStr("tokenizer.ggml.model", f.TokenizerModel)
		n++
	}
	if f.Pre != "" {
		b.kvStr("tokenizer.ggml.pre", f.Pre)
		n++
	}
	return n
}

// file assembles one GGUF file from its keys and tensors. pad false leaves a file without tensors
// unpadded, as gguf-split leaves a first part that holds only the metadata.
func file(kvCount int, kvs []byte, names []string, dataBytes int, pad bool) []byte {
	var b w
	b.WriteString("GGUF")
	b.u32(3)
	b.u64(uint64(len(names)))
	b.u64(uint64(kvCount))
	b.Write(kvs)
	data := (dataBytes + 31) / 32 * 32
	for i, n := range names {
		b.str(n)
		b.u32(2)
		b.u64(8)
		b.u64(uint64(dataBytes / 8))
		b.u32(0) // F32
		b.u64(uint64(i * data))
	}
	if !pad && len(names) == 0 {
		return b.Bytes()
	}
	for b.Len()%32 != 0 {
		b.WriteByte(0)
	}
	for i := range names {
		b.Write(bytes.Repeat([]byte{byte(i + 1)}, data))
	}
	return b.Bytes()
}

// Build returns the file's bytes. A SplitCount above 1 only labels the file as part 1 of a set.
func Build(f File) []byte {
	var kv w
	n := modelKVs(&kv, f)
	if f.SplitCount > 1 {
		kv.kvU16("split.count", uint16(f.SplitCount))
		kv.kvU16("split.no", 0)
		n += 2
	}
	return file(n, kv.Bytes(), Names(f), f.DataBytes, true)
}

// BuildSplit returns a split set as gguf-split writes one: the first part has every key of the
// model, the later parts only the split keys, and each part its own tensor table with offsets from
// its own data section. With metaFirst the first part holds no tensors and ends right after its
// header, as unsloth's large sets do; the tensors are dealt in order over the parts that hold them.
func BuildSplit(f File, parts int, metaFirst bool) [][]byte {
	names := Names(f)
	holders := parts
	if metaFirst {
		holders--
	}
	per := (len(names) + holders - 1) / holders
	out := make([][]byte, 0, parts)
	next := 0
	for no := 0; no < parts; no++ {
		var mine []string
		if !(metaFirst && no == 0) {
			end := min(next+per, len(names))
			mine = names[next:end]
			next = end
		}
		var kv w
		n := 0
		if no == 0 {
			n = modelKVs(&kv, f)
		}
		kv.kvU16("split.no", uint16(no))
		kv.kvU16("split.count", uint16(parts))
		kv.str("split.tensors.count")
		kv.u32(5) // i32
		binary.Write(&kv, binary.LittleEndian, int32(len(names)))
		out = append(out, file(n+3, kv.Bytes(), mine, f.DataBytes, false))
	}
	return out
}
