package fixture

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"hash/fnv"
	"math"
	"math/rand/v2"
	"strings"
)

// The files of the fixture Hub's repositories are generated, not embedded:
// every family gets its own bytes, so that two rows running side by side
// never share a blob in the mirror's store and never see each other's
// downloads. They are real files all the same. A safetensors checkpoint and
// a torch checkpoint of a tiny GPT-2 that transformers loads, a tokenizer
// that tokenizers loads, and parquet files that pyarrow and datasets read:
// a row that fails then fails on the mirror, not on the fixture.

// tinyGPT2 is the shape of the generated GPT-2: small enough that its
// weights are a few tens of kilobytes, large enough to be a real model with
// two layers and two heads.
var tinyGPT2 = struct{ vocab, positions, embd, layers, heads int }{64, 32, 16, 2, 2}

// tensor is one named float32 tensor of a generated checkpoint.
type tensor struct {
	name  string
	shape []int
	data  []float32
}

// seeded is a deterministic source for one seed string: the same family
// and file always give the same bytes, which a pinned expectation needs.
func seeded(seed string) *rand.Rand {
	h := fnv.New64a()
	h.Write([]byte(seed))
	s := h.Sum64()
	return rand.New(rand.NewPCG(s, s^0x9e3779b97f4a7c15))
}

func numel(shape []int) int {
	n := 1
	for _, d := range shape {
		n *= d
	}
	return n
}

// gpt2Tensors are the weights of GPT2LMHeadModel under the names
// transformers saves them with. lm_head.weight is tied to the token
// embedding and, as in the real gpt2 checkpoints, not stored.
func gpt2Tensors(seed string) []tensor {
	g := tinyGPT2
	r := seeded(seed)
	normal := func(name string, shape ...int) tensor {
		d := make([]float32, numel(shape))
		for i := range d {
			d[i] = float32(r.NormFloat64() * 0.02)
		}
		return tensor{name, shape, d}
	}
	fill := func(name string, v float32, shape ...int) tensor {
		d := make([]float32, numel(shape))
		for i := range d {
			d[i] = v
		}
		return tensor{name, shape, d}
	}
	e := g.embd
	ts := []tensor{
		normal("transformer.wte.weight", g.vocab, e),
		normal("transformer.wpe.weight", g.positions, e),
	}
	for i := range g.layers {
		p := fmt.Sprintf("transformer.h.%d.", i)
		ts = append(ts,
			fill(p+"ln_1.weight", 1, e), fill(p+"ln_1.bias", 0, e),
			normal(p+"attn.c_attn.weight", e, 3*e), fill(p+"attn.c_attn.bias", 0, 3*e),
			normal(p+"attn.c_proj.weight", e, e), fill(p+"attn.c_proj.bias", 0, e),
			fill(p+"ln_2.weight", 1, e), fill(p+"ln_2.bias", 0, e),
			normal(p+"mlp.c_fc.weight", e, 4*e), fill(p+"mlp.c_fc.bias", 0, 4*e),
			normal(p+"mlp.c_proj.weight", 4*e, e), fill(p+"mlp.c_proj.bias", 0, e),
		)
	}
	return append(ts, fill("transformer.ln_f.weight", 1, e), fill("transformer.ln_f.bias", 0, e))
}

// linearTensors are the weights of the remote-code model: one Linear.
func linearTensors(seed string, size int) []tensor {
	r := seeded(seed)
	w := make([]float32, size*size)
	for i := range w {
		w[i] = float32(r.NormFloat64() * 0.02)
	}
	return []tensor{{"linear.weight", []int{size, size}, w}, {"linear.bias", []int{size}, make([]float32, size)}}
}

func parameters(ts []tensor) int {
	n := 0
	for _, t := range ts {
		n += numel(t.shape)
	}
	return n
}

func float32s(d []float32) []byte {
	out := make([]byte, 4*len(d))
	for i, v := range d {
		binary.LittleEndian.PutUint32(out[4*i:], math.Float32bits(v))
	}
	return out
}

// safetensors is the safetensors format: a little-endian u64 header length,
// a JSON header padded with spaces to 8 bytes, then the tensors' bytes one
// after the other, as the offsets say.
func safetensors(ts []tensor) []byte {
	var h strings.Builder
	h.WriteString(`{"__metadata__":{"format":"pt"}`)
	off := 0
	for _, t := range ts {
		shape, _ := json.Marshal(t.shape)
		name, _ := json.Marshal(t.name)
		n := 4 * len(t.data)
		fmt.Fprintf(&h, `,%s:{"dtype":"F32","shape":%s,"data_offsets":[%d,%d]}`, name, shape, off, off+n)
		off += n
	}
	h.WriteString("}")
	header := h.String()
	for len(header)%8 != 0 {
		header += " "
	}
	var b bytes.Buffer
	binary.Write(&b, binary.LittleEndian, uint64(len(header)))
	b.WriteString(header)
	for _, t := range ts {
		b.Write(float32s(t.data))
	}
	return b.Bytes()
}

// torchCheckpoint is what torch.save writes for a state dict: a stored
// (uncompressed) zip whose data.pkl is a protocol 2 pickle of an
// OrderedDict of tensors rebuilt by torch._utils._rebuild_tensor_v2 from
// persistent storages, and whose data/<n> records hold the storages. The
// pickle uses only what torch.load's weights_only unpickler accepts, which
// is also what a pickle scanner sees in a real pytorch_model.bin.
func torchCheckpoint(archive string, ts []tensor) []byte {
	var p pickle
	p.op(0x80, 2) // PROTO 2
	p.global("collections", "OrderedDict")
	p.op(')', 'R') // EMPTY_TUPLE, REDUCE: OrderedDict()
	p.op('(')      // MARK
	for i, t := range ts {
		p.str(t.name)
		p.global("torch._utils", "_rebuild_tensor_v2")
		p.op('(') // the arguments
		p.op('(') // the persistent id
		p.str("storage")
		p.global("torch", "FloatStorage")
		p.str(fmt.Sprint(i))
		p.str("cpu")
		p.int(numel(t.shape))
		p.op('t', 'Q') // TUPLE, BINPERSID
		p.int(0)       // storage offset
		p.tuple(t.shape)
		p.tuple(strides(t.shape))
		p.op(0x89) // NEWFALSE: requires_grad
		p.global("collections", "OrderedDict")
		p.op(')', 'R') // backward hooks
		p.op('t', 'R') // TUPLE, REDUCE
	}
	p.op('u', '.') // SETITEMS, STOP

	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	stored := func(name string, body []byte) {
		h := &zip.FileHeader{Name: archive + "/" + name, Method: zip.Store, Modified: wheelEpoch,
			CRC32: crc32.ChecksumIEEE(body), CompressedSize64: uint64(len(body)), UncompressedSize64: uint64(len(body))}
		w, err := zw.CreateRaw(h)
		if err != nil {
			panic("fixture: " + err.Error())
		}
		w.Write(body)
	}
	stored("data.pkl", p.b.Bytes())
	stored("byteorder", []byte("little"))
	for i, t := range ts {
		stored(fmt.Sprintf("data/%d", i), float32s(t.data))
	}
	stored("version", []byte("3\n"))
	if err := zw.Close(); err != nil {
		panic("fixture: " + err.Error())
	}
	return b.Bytes()
}

func strides(shape []int) []int {
	out := make([]int, len(shape))
	s := 1
	for i := len(shape) - 1; i >= 0; i-- {
		out[i] = s
		s *= shape[i]
	}
	return out
}

// pickle writes the few pickle opcodes a state dict needs.
type pickle struct{ b bytes.Buffer }

func (p *pickle) op(ops ...byte) { p.b.Write(ops) }

func (p *pickle) global(module, name string) {
	p.b.WriteString("c" + module + "\n" + name + "\n")
}

func (p *pickle) str(s string) {
	p.b.WriteByte('X') // BINUNICODE
	binary.Write(&p.b, binary.LittleEndian, uint32(len(s)))
	p.b.WriteString(s)
}

func (p *pickle) int(n int) {
	switch {
	case n >= 0 && n < 1<<8:
		p.op('K', byte(n)) // BININT1
	case n >= 0 && n < 1<<16:
		p.op('M') // BININT2
		binary.Write(&p.b, binary.LittleEndian, uint16(n))
	default:
		p.op('J') // BININT
		binary.Write(&p.b, binary.LittleEndian, int32(n))
	}
}

func (p *pickle) tuple(ns []int) {
	p.op('(')
	for _, n := range ns {
		p.int(n)
	}
	p.op('t')
}

// hfTokenizer is a word-level tokenizer in the tokenizers library's JSON
// format, which transformers' PreTrainedTokenizerFast loads with no other
// file. Its vocabulary has exactly tinyGPT2.vocab entries, and the family's
// name is one of them, so the file differs from one family to the next.
func hfTokenizer(family string) []byte {
	specials := []string{"[UNK]", "[PAD]", "<|endoftext|>"}
	words := strings.Fields(`the a mirror model weights cache hub file read only
		local offline data set train test split label text token one two three four
		five six seven eight nine ten is are was of to in and or not on at by for with
		from as it this that be has have had do does did can will would should may
		must shall`)
	vocab := append(append(append([]string{}, specials...), family), words...)[:tinyGPT2.vocab]
	type added struct {
		ID         int    `json:"id"`
		Content    string `json:"content"`
		SingleWord bool   `json:"single_word"`
		Lstrip     bool   `json:"lstrip"`
		Rstrip     bool   `json:"rstrip"`
		Normalized bool   `json:"normalized"`
		Special    bool   `json:"special"`
	}
	var addedTokens []added
	for i, s := range specials {
		addedTokens = append(addedTokens, added{ID: i, Content: s, Special: true})
	}
	var v strings.Builder
	v.WriteString("{")
	for i, w := range vocab {
		if i > 0 {
			v.WriteString(",")
		}
		name, _ := json.Marshal(w)
		fmt.Fprintf(&v, "%s:%d", name, i)
	}
	v.WriteString("}")
	doc := map[string]any{
		"version": "1.0", "truncation": nil, "padding": nil, "added_tokens": addedTokens,
		"normalizer": nil, "pre_tokenizer": map[string]string{"type": "Whitespace"},
		"post_processor": nil, "decoder": nil,
		"model": map[string]any{"type": "WordLevel", "vocab": json.RawMessage(v.String()), "unk_token": "[UNK]"},
	}
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		panic("fixture: " + err.Error())
	}
	return append(b, '\n')
}

// parquetRow is one row of a generated dataset split.
type parquetRow struct {
	text  string
	label int64
}

// parquetFile is a Parquet file with one row group, two REQUIRED columns
// ("text", a UTF-8 BYTE_ARRAY, and "label", an INT64), PLAIN encoded and
// uncompressed: the smallest file pyarrow reads as a table of a string and
// an integer column, which is what datasets turns into a split.
func parquetFile(rows []parquetRow) []byte {
	var b bytes.Buffer
	b.WriteString("PAR1")
	type chunk struct {
		typ, conv   int32
		name        string
		offset, all int64
		values      []byte
	}
	var text, label bytes.Buffer
	for _, r := range rows {
		binary.Write(&text, binary.LittleEndian, uint32(len(r.text)))
		text.WriteString(r.text)
		binary.Write(&label, binary.LittleEndian, r.label)
	}
	const byteArray, int64Type, utf8, none = 6, 2, 0, -1
	chunks := []*chunk{{typ: byteArray, conv: utf8, name: "text", values: text.Bytes()},
		{typ: int64Type, conv: none, name: "label", values: label.Bytes()}}
	for _, c := range chunks {
		var h thrift
		h.i32(1, 0) // DATA_PAGE
		h.i32(2, int32(len(c.values)))
		h.i32(3, int32(len(c.values)))
		h.begin(5) // DataPageHeader
		h.i32(1, int32(len(rows)))
		h.i32(2, 0) // PLAIN
		h.i32(3, 3) // RLE
		h.i32(4, 3) // RLE
		h.end()
		h.stop()
		c.offset = int64(b.Len())
		b.Write(h.b.Bytes())
		b.Write(c.values)
		c.all = int64(b.Len()) - c.offset
	}
	var m thrift
	m.i32(1, 1) // version
	m.list(2, 12, len(chunks)+1)
	m.item()
	m.bin(4, "schema")
	m.i32(5, int32(len(chunks)))
	m.end()
	for _, c := range chunks {
		m.item()
		m.i32(1, c.typ)
		m.i32(3, 0) // REQUIRED
		m.bin(4, c.name)
		if c.conv != none {
			m.i32(6, c.conv)
		}
		m.end()
	}
	m.i64(3, int64(len(rows)))
	m.list(4, 12, 1)
	m.item() // RowGroup
	m.list(1, 12, len(chunks))
	var total int64
	for _, c := range chunks {
		m.item() // ColumnChunk
		m.i64(2, c.offset)
		m.begin(3) // ColumnMetaData
		m.i32(1, c.typ)
		m.list(2, 5, 2)
		m.varint(zigzag(0)) // PLAIN
		m.varint(zigzag(3)) // RLE
		m.list(3, 8, 1)
		m.varint(uint64(len(c.name)))
		m.b.WriteString(c.name)
		m.i32(4, 0) // UNCOMPRESSED
		m.i64(5, int64(len(rows)))
		m.i64(6, c.all)
		m.i64(7, c.all)
		m.i64(9, c.offset)
		m.end()
		m.end()
		total += c.all
	}
	m.i64(2, total)
	m.i64(3, int64(len(rows)))
	m.end()
	m.bin(6, "kissmirror fixture")
	m.stop()
	b.Write(m.b.Bytes())
	binary.Write(&b, binary.LittleEndian, uint32(m.b.Len()))
	b.WriteString("PAR1")
	return b.Bytes()
}

// thrift is the Thrift compact protocol, as much of it as a Parquet footer
// and page header need. Fields are written in increasing id order within a
// struct, so every field header is the short, delta form.
type thrift struct {
	b    bytes.Buffer
	last []int16 // the last field id of each open struct
	cur  int16
}

func zigzag(n int64) uint64 { return uint64((n << 1) ^ (n >> 63)) }

func (t *thrift) varint(u uint64) {
	var buf [binary.MaxVarintLen64]byte
	t.b.Write(buf[:binary.PutUvarint(buf[:], u)])
}

func (t *thrift) field(id int16, typ byte) {
	t.b.WriteByte(byte(id-t.cur)<<4 | typ)
	t.cur = id
}

func (t *thrift) i32(id int16, v int32) { t.field(id, 5); t.varint(zigzag(int64(v))) }
func (t *thrift) i64(id int16, v int64) { t.field(id, 6); t.varint(zigzag(v)) }

func (t *thrift) bin(id int16, s string) {
	t.field(id, 8)
	t.varint(uint64(len(s)))
	t.b.WriteString(s)
}

// begin opens a struct field; item opens a struct element of a list.
func (t *thrift) begin(id int16) { t.field(id, 12); t.item() }
func (t *thrift) item()          { t.last = append(t.last, t.cur); t.cur = 0 }

// end closes the innermost struct.
func (t *thrift) end() {
	t.b.WriteByte(0)
	t.cur = t.last[len(t.last)-1]
	t.last = t.last[:len(t.last)-1]
}

func (t *thrift) stop() { t.b.WriteByte(0) }

func (t *thrift) list(id int16, elem byte, n int) {
	t.field(id, 9)
	if n < 15 {
		t.b.WriteByte(byte(n)<<4 | elem)
		return
	}
	t.b.WriteByte(0xf0 | elem)
	t.varint(uint64(n))
}
