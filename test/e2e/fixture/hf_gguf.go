package fixture

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
)

// The fixture Hub's GGUF model: the file a user fetches with the hf guide's
// Ollama snippet and imports with ollama create (AI spec §14.5). It is a
// real GGUF v3 of a tiny llama-architecture model that llama.cpp and
// Ollama load, generated like every other file of the Hub, so that each
// family has its own bytes.
//
// Its weights are not random: they make the model answer "ok" to any
// prompt, then stop, so that a row can run it and read a fixed answer.
// Attention and the feed-forward layer are zero, so the last hidden state
// is the last token's embedding; every token embeds on dimension 0 except
// "▁ok", which embeds on dimension 1; the output layer maps dimension 0 to
// "▁ok" and dimension 1 to the end of text.

// HFGGUFFile is the name of the GGUF model's weights in its repository.
const HFGGUFFile = "tiny-llama-F32.gguf"

// tinyLlama is the shape of the generated llama: one block of two heads of
// 16, about 120 KB of F32 weights, which Ollama 0.34.4 loads and runs on
// the CPU (checked with the hf-ollama row).
var tinyLlama = struct{ embd, ff, layers, heads, context int }{32, 64, 1, 2, 128}

// The GGUF value types (ggml's gguf.h) this generator writes.
const (
	ggufUint32  = 4
	ggufInt32   = 5
	ggufFloat32 = 6
	ggufBool    = 7
	ggufString  = 8
	ggufArray   = 9
)

// ggufAlignment is GGUF's default alignment of tensor data.
const ggufAlignment = 32

// llamaVocab is a SentencePiece vocabulary as llama.cpp's "llama" tokenizer
// reads one: the three special tokens, the 256 byte tokens its byte
// fallback needs, the word boundary, the answer, and the lower-case
// letters, so that any prompt tokenizes. It returns the tokens, their
// scores and types, and the answer's id.
func llamaVocab() (tokens []string, scores []float32, types []int32, ok int) {
	add := func(tok string, score float32, typ int32) {
		tokens, scores, types = append(tokens, tok), append(scores, score), append(types, typ)
	}
	// Types: 1 normal, 2 unknown, 3 control, 6 byte (llama_token_type).
	add("<unk>", 0, 2)
	add("<s>", 0, 3)
	add("</s>", 0, 3)
	for b := range 256 {
		add(fmt.Sprintf("<0x%02X>", b), 0, 6)
	}
	add("▁", -1, 1)
	ok = len(tokens)
	add("▁ok", -2, 1)
	for c := 'a'; c <= 'z'; c++ {
		add(string(c), -3, 1)
	}
	return tokens, scores, types, ok
}

// ggufModel is the GGUF file of the family's tiny llama.
func ggufModel(family string) []byte {
	l := tinyLlama
	tokens, scores, types, ok := llamaVocab()
	vocab := len(tokens)
	const eos = 2

	var kv bytes.Buffer
	nkv := 0
	key := func(k string, typ uint32) {
		writeGGUFString(&kv, k)
		binary.Write(&kv, binary.LittleEndian, typ)
		nkv++
	}
	u32 := func(k string, v uint32) { key(k, ggufUint32); binary.Write(&kv, binary.LittleEndian, v) }
	str := func(k, v string) { key(k, ggufString); writeGGUFString(&kv, v) }

	str("general.architecture", "llama")
	str("general.name", family+" tiny llama")
	u32("general.file_type", 0) // all F32
	u32("llama.context_length", uint32(l.context))
	u32("llama.embedding_length", uint32(l.embd))
	u32("llama.block_count", uint32(l.layers))
	u32("llama.feed_forward_length", uint32(l.ff))
	u32("llama.attention.head_count", uint32(l.heads))
	u32("llama.attention.head_count_kv", uint32(l.heads))
	u32("llama.rope.dimension_count", uint32(l.embd/l.heads))
	u32("llama.vocab_size", uint32(vocab))
	key("llama.attention.layer_norm_rms_epsilon", ggufFloat32)
	binary.Write(&kv, binary.LittleEndian, float32(1e-5))
	str("tokenizer.ggml.model", "llama")
	key("tokenizer.ggml.tokens", ggufArray)
	binary.Write(&kv, binary.LittleEndian, uint32(ggufString))
	binary.Write(&kv, binary.LittleEndian, uint64(vocab))
	for _, t := range tokens {
		writeGGUFString(&kv, t)
	}
	key("tokenizer.ggml.scores", ggufArray)
	binary.Write(&kv, binary.LittleEndian, uint32(ggufFloat32))
	binary.Write(&kv, binary.LittleEndian, uint64(vocab))
	binary.Write(&kv, binary.LittleEndian, scores)
	key("tokenizer.ggml.token_type", ggufArray)
	binary.Write(&kv, binary.LittleEndian, uint32(ggufInt32))
	binary.Write(&kv, binary.LittleEndian, uint64(vocab))
	binary.Write(&kv, binary.LittleEndian, types)
	u32("tokenizer.ggml.unknown_token_id", 0)
	u32("tokenizer.ggml.bos_token_id", 1)
	u32("tokenizer.ggml.eos_token_id", eos)
	key("tokenizer.ggml.add_bos_token", ggufBool)
	kv.WriteByte(1)
	key("tokenizer.ggml.add_eos_token", ggufBool)
	kv.WriteByte(0)

	// The tensors, their dimensions innermost first as GGUF lists them.
	zeros := func(name string, dims ...int) tensor {
		return tensor{name, dims, make([]float32, numel(dims))}
	}
	ones := func(name string, n int) tensor {
		t := zeros(name, n)
		for i := range t.data {
			t.data[i] = 1
		}
		return t
	}
	embd := zeros("token_embd.weight", l.embd, vocab)
	for tok := range vocab {
		embd.data[tok*l.embd] = 1
	}
	embd.data[ok*l.embd], embd.data[ok*l.embd+1] = 0, 1
	out := zeros("output.weight", l.embd, vocab)
	out.data[ok*l.embd] = 20
	out.data[eos*l.embd+1] = 20
	ts := []tensor{embd, ones("output_norm.weight", l.embd), out}
	for i := range l.layers {
		p := fmt.Sprintf("blk.%d.", i)
		ts = append(ts,
			ones(p+"attn_norm.weight", l.embd),
			zeros(p+"attn_q.weight", l.embd, l.embd), zeros(p+"attn_k.weight", l.embd, l.embd),
			zeros(p+"attn_v.weight", l.embd, l.embd), zeros(p+"attn_output.weight", l.embd, l.embd),
			ones(p+"ffn_norm.weight", l.embd),
			zeros(p+"ffn_gate.weight", l.embd, l.ff), zeros(p+"ffn_up.weight", l.embd, l.ff),
			zeros(p+"ffn_down.weight", l.ff, l.embd),
		)
	}

	var b bytes.Buffer
	b.WriteString("GGUF")
	binary.Write(&b, binary.LittleEndian, uint32(3))
	binary.Write(&b, binary.LittleEndian, uint64(len(ts)))
	binary.Write(&b, binary.LittleEndian, uint64(nkv))
	b.Write(kv.Bytes())
	off := 0
	for _, t := range ts {
		writeGGUFString(&b, t.name)
		binary.Write(&b, binary.LittleEndian, uint32(len(t.shape)))
		for _, d := range t.shape {
			binary.Write(&b, binary.LittleEndian, uint64(d))
		}
		binary.Write(&b, binary.LittleEndian, uint32(0)) // GGML_TYPE_F32
		binary.Write(&b, binary.LittleEndian, uint64(off))
		off = ggufAlign(off + 4*len(t.data))
	}
	b.Write(make([]byte, ggufAlign(b.Len())-b.Len()))
	for _, t := range ts {
		start := b.Len()
		for _, v := range t.data {
			binary.Write(&b, binary.LittleEndian, math.Float32bits(v))
		}
		b.Write(make([]byte, ggufAlign(b.Len()-start)-(b.Len()-start)))
	}
	return b.Bytes()
}

func writeGGUFString(b *bytes.Buffer, s string) {
	binary.Write(b, binary.LittleEndian, uint64(len(s)))
	b.WriteString(s)
}

func ggufAlign(n int) int { return (n + ggufAlignment - 1) / ggufAlignment * ggufAlignment }
