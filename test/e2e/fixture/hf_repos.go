package fixture

import (
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"sort"
	"strings"
	"time"
)

// The repositories of the fixture Hub (AI spec §5, survey §7.2): per family,
// the models and datasets every hf row of the matrix needs, each with its
// commits, its refs, and files whose hashes are computed the way the Hub
// computes them.

// HFNames are the repositories of one family. Each id is "<family>/<name>",
// except the two legacy ids, which are one segment as gpt2 and squad were.
type HFNames struct {
	// GPT2 is a tiny GPT-2 that transformers loads: config, safetensors
	// weights (an LFS file), a tokenizer. It has two commits, main on the
	// second one.
	GPT2 string
	// GPT2Copy holds a byte-identical model.safetensors under another id,
	// as a fork does: one blob, two repositories (AI spec §6.1).
	GPT2Copy string
	// Pickle has its weights only as pytorch_model.bin, a torch pickle.
	Pickle string
	// RemoteCode has a configuration_*.py and a modeling_*.py that
	// transformers runs with trust_remote_code.
	RemoteCode string
	// Gated is gated "manual": its info, tree and README are public, its
	// other files answer 401 GatedRepo without the upstream token.
	Gated string
	// Parquet is a dataset of two parquet splits, with a
	// refs/convert/parquet ref holding the same bytes under
	// default/<split>/0000.parquet.
	Parquet string
	// Script is a dataset with a loading script, <name>.py.
	Script string
	// Many is a dataset of more files than a tree page holds.
	Many string
	// GGUF holds a tiny llama as one GGUF file, HFGGUFFile, which Ollama
	// imports with ollama create (AI spec §14.5); GGUFFile is that file's
	// name, for a row's script.
	GGUF, GGUFFile string
	// LegacyModel is the one-segment id of GPT2: the Hub serves it in place
	// on resolve and redirects it on the API. LegacyDataset is Parquet's,
	// redirected everywhere.
	LegacyModel, LegacyDataset string
}

// HFFamily names the repositories of a family.
func HFFamily(family string) HFNames {
	return HFNames{
		GPT2: family + "/tiny-gpt2", GPT2Copy: family + "/tiny-gpt2-copy", Pickle: family + "/tiny-pickle",
		RemoteCode: family + "/tiny-remote-code", Gated: family + "/tiny-gated",
		Parquet: family + "/tiny-parquet", Script: family + "/tiny-script", Many: family + "/tiny-many",
		GGUF: family + "/tiny-gguf", GGUFFile: HFGGUFFile,
		LegacyModel: family + "-gpt2", LegacyDataset: family + "-parquet",
	}
}

// HFManyFiles is how many data files the Many dataset holds: more than one
// tree page of 1 000 entries.
const HFManyFiles = 1205

// HF repository types, as the API paths spell them in the plural.
const (
	HFModel   = "model"
	HFDataset = "dataset"
)

// HFRepo is one repository of the fixture Hub.
type HFRepo struct {
	Type    string // HFModel or HFDataset
	ID      string // the canonical id
	Legacy  string // the one-segment id the Hub also answers for, or ""
	Family  string
	MongoID string // the Hub's _id, which the CDN URLs carry
	Gated   string // "" for a public repo, "auto" or "manual"

	commits []*HFCommit // oldest first
	byID    map[string]*HFCommit
	refs    map[string]string // ref name -> commit; guarded by the Hub's mutex once served
	card    map[string]any    // the info's model-only fields
}

// Commits are the repository's commits, oldest first.
func (r *HFRepo) Commits() []*HFCommit { return r.commits }

// Commit is a commit by its full sha, or nil.
func (r *HFRepo) Commit(sha string) *HFCommit { return r.byID[sha] }

// APIPath is the repository's info path: /api/models/<id> or
// /api/datasets/<id>.
func (r *HFRepo) APIPath() string { return "/api/" + r.Type + "s/" + r.ID }

// ResolvePath is where a file of a revision resolves: /<id>/resolve/... for
// a model, /datasets/<id>/resolve/... for a dataset. The revision is
// path-escaped, as every client sends it.
func (r *HFRepo) ResolvePath(rev, file string) string {
	return r.webPrefix() + "/resolve/" + pathEscape(rev) + "/" + file
}

func (r *HFRepo) webPrefix() string {
	if r.Type == HFDataset {
		return "/datasets/" + r.ID
	}
	return "/" + r.ID
}

// CDNPath is the path of an LFS file on the CDN host, which is what the
// counts of one blob's downloads are kept under.
func (r *HFRepo) CDNPath(f *HFFile) string { return "/xet-bridge-us/" + r.MongoID + "/" + f.XetHash }

// ResolveCachePath is where a regular file of a commit is served after the
// Hub's relative 307.
func (r *HFRepo) ResolveCachePath(commit, file string) string {
	return "/api/resolve-cache/" + r.Type + "s/" + r.ID + "/" + commit + "/" + file
}

// HFCommit is one commit: its files, sorted by path.
type HFCommit struct {
	SHA   string
	Title string
	Date  time.Time
	Files []*HFFile

	parent *HFCommit // nil for the first commit of a history
	byPath map[string]*HFFile
	dirs   map[string]bool // every directory, "" excluded
}

// File is a file of the commit by path, or nil.
func (c *HFCommit) File(path string) *HFFile { return c.byPath[path] }

// HFFile is one file of a commit and the hashes the Hub publishes for it.
type HFFile struct {
	Path  string
	Bytes []byte
	LFS   bool // stored in LFS, and so in Xet: served by a 302 to the CDN
	// BlobID is the git blob sha1 of what git stores: the content for a
	// regular file, the LFS pointer for an LFS file (the info's blobId and
	// the tree's oid).
	BlobID string
	// SHA256 is the sha256 of the content, the LFS oid; set for LFS files.
	SHA256 string
	// XetHash stands in for the Xet merkle hash: the CDN's ETag and the last
	// segment of the CDN URL.
	XetHash     string
	PointerSize int
}

// ETag is what the Hub publishes as the file's hash in X-Linked-Etag: the
// git sha1 of a regular file, the sha256 of an LFS file.
func (f *HFFile) ETag() string {
	if f.LFS {
		return f.SHA256
	}
	return f.BlobID
}

// GitBlobSHA1 is git's object id of a blob: sha1("blob <size>\x00" +
// content), which is what the Hub publishes for a regular file and what the
// mirror verifies it against (AI spec §6.3).
func GitBlobSHA1(b []byte) string {
	h := sha1.New()
	fmt.Fprintf(h, "blob %d\x00", len(b))
	h.Write(b)
	return hex.EncodeToString(h.Sum(nil))
}

func newHFFile(path string, b []byte, lfs bool) *HFFile {
	f := &HFFile{Path: path, Bytes: b, LFS: lfs}
	if !lfs {
		f.BlobID = GitBlobSHA1(b)
		return f
	}
	f.SHA256 = hexSum(b)
	pointer := fmt.Sprintf("version https://git-lfs.github.com/spec/v1\noid sha256:%s\nsize %d\n", f.SHA256, len(b))
	f.PointerSize = len(pointer)
	f.BlobID = GitBlobSHA1([]byte(pointer))
	x := sha256.Sum256(append([]byte("xet\x00"), b...))
	f.XetHash = hex.EncodeToString(x[:])
	return f
}

// newHFCommit builds a commit whose sha is derived from the repository and
// its files, so that it is the same on every run.
func newHFCommit(repo, title string, date time.Time, files []*HFFile) *HFCommit {
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	h := sha1.New()
	fmt.Fprintf(h, "commit\x00%s\x00%s\x00", repo, title)
	c := &HFCommit{Title: title, Date: date, Files: files, byPath: map[string]*HFFile{}, dirs: map[string]bool{}}
	for _, f := range files {
		fmt.Fprintf(h, "%s %s\n", f.Path, f.BlobID)
		c.byPath[f.Path] = f
		for d := f.Path; strings.Contains(d, "/"); {
			d = d[:strings.LastIndexByte(d, '/')]
			c.dirs[d] = true
		}
	}
	c.SHA = hex.EncodeToString(h.Sum(nil))
	return c
}

// treeOID stands in for a git tree's oid: the tree listing and its cursor
// carry it, and a cursor is only good for the tree it was made in.
func (c *HFCommit) treeOID(dir string) string {
	s := sha1.Sum([]byte("tree\x00" + c.SHA + "\x00" + dir))
	return hex.EncodeToString(s[:])
}

func mongoID(kind, id string) string {
	s := sha1.Sum([]byte(kind + "\x00" + id))
	return hex.EncodeToString(s[:12])
}

func gitattributes(id string) []byte {
	return []byte("*.bin filter=lfs diff=lfs merge=lfs -text\n" +
		"*.parquet filter=lfs diff=lfs merge=lfs -text\n" +
		"*.safetensors filter=lfs diff=lfs merge=lfs -text\n" +
		"# " + id + "\n")
}

func readme(id, body string) []byte {
	return []byte("---\nlicense: mit\n---\n\n# " + id + "\n\n" + body + "\n\nGenerated by the KissMirror offline client matrix.\n")
}

func gpt2Config(family string, commit int) []byte {
	g := tinyGPT2
	doc := map[string]any{
		"architectures": []string{"GPT2LMHeadModel"}, "model_type": "gpt2",
		"vocab_size": g.vocab, "n_positions": g.positions, "n_embd": g.embd, "n_layer": g.layers, "n_head": g.heads,
		"bos_token_id": 2, "eos_token_id": 2, "pad_token_id": 1,
		"fixture_family": family, "fixture_commit": commit,
	}
	b, _ := json.MarshalIndent(doc, "", "  ")
	return append(b, '\n')
}

func tokenizerConfig(family string) []byte {
	return []byte(fmt.Sprintf(`{
  "tokenizer_class": "PreTrainedTokenizerFast",
  "unk_token": "[UNK]",
  "pad_token": "[PAD]",
  "bos_token": "<|endoftext|>",
  "eos_token": "<|endoftext|>",
  "model_max_length": 32,
  "fixture_family": %q
}
`, family))
}

// buildHFFamily is every repository of one family.
func buildHFFamily(family string) []*HFRepo {
	n := HFFamily(family)
	day := func(d int) time.Time { return wheelEpoch.AddDate(0, 0, d) }
	var repos []*HFRepo
	add := func(typ, id, gated string, card map[string]any, commits ...*HFCommit) *HFRepo {
		r := &HFRepo{Type: typ, ID: id, Family: family, MongoID: mongoID(typ, id), Gated: gated,
			commits: commits, byID: map[string]*HFCommit{}, refs: map[string]string{}, card: maps.Clone(card)}
		for i, c := range commits {
			r.byID[c.SHA] = c
			if i > 0 {
				c.parent = commits[i-1]
			}
		}
		r.refs["main"] = commits[len(commits)-1].SHA
		repos = append(repos, r)
		return r
	}
	gpt2Card := func(ts []tensor) map[string]any {
		c := map[string]any{"pipeline_tag": "text-generation", "library_name": "transformers",
			"config": map[string]any{"architectures": []string{"GPT2LMHeadModel"}, "model_type": "gpt2"}}
		if ts != nil {
			c["safetensors"] = map[string]any{"parameters": map[string]int{"F32": parameters(ts)}, "total": parameters(ts)}
		}
		return c
	}

	// The GPT-2: the second commit changes config.json and adds
	// generation_config.json; the weights and the tokenizer stay.
	weights := gpt2Tensors(n.GPT2)
	st := safetensors(weights)
	tok := hfTokenizer(family)
	gpt2Files := func(commit int) []*HFFile {
		fs := []*HFFile{
			newHFFile(".gitattributes", gitattributes(n.GPT2), false),
			newHFFile("README.md", readme(n.GPT2, "A tiny GPT-2 with random weights."), false),
			newHFFile("config.json", gpt2Config(family, commit), false),
			newHFFile("model.safetensors", st, true),
			newHFFile("tokenizer.json", tok, false),
			newHFFile("tokenizer_config.json", tokenizerConfig(family), false),
		}
		if commit == 2 {
			fs = append(fs, newHFFile("generation_config.json",
				[]byte(fmt.Sprintf(`{"bos_token_id": 2, "eos_token_id": 2, "pad_token_id": 1, "fixture_family": %q}`+"\n", family)), false))
		}
		return fs
	}
	gpt2 := add(HFModel, n.GPT2, "", gpt2Card(weights),
		newHFCommit(n.GPT2, "Initial commit", day(1), gpt2Files(1)),
		newHFCommit(n.GPT2, "Add generation_config.json", day(2), gpt2Files(2)))
	gpt2.Legacy = n.LegacyModel

	add(HFModel, n.GPT2Copy, "", gpt2Card(weights), newHFCommit(n.GPT2Copy, "Initial commit", day(3), []*HFFile{
		newHFFile(".gitattributes", gitattributes(n.GPT2Copy), false),
		newHFFile("README.md", readme(n.GPT2Copy, "A copy of "+n.GPT2+"'s weights."), false),
		newHFFile("config.json", gpt2Config(family, 3), false),
		newHFFile("model.safetensors", st, true),
		newHFFile("tokenizer.json", tok, false),
		newHFFile("tokenizer_config.json", tokenizerConfig(family), false),
	}))

	add(HFModel, n.Pickle, "", gpt2Card(nil), newHFCommit(n.Pickle, "Initial commit", day(4), []*HFFile{
		newHFFile(".gitattributes", gitattributes(n.Pickle), false),
		newHFFile("README.md", readme(n.Pickle, "A tiny GPT-2 whose weights are only a pickle."), false),
		newHFFile("config.json", gpt2Config(family, 4), false),
		newHFFile("pytorch_model.bin", torchCheckpoint("pytorch_model", gpt2Tensors(n.Pickle)), true),
		newHFFile("tokenizer.json", tok, false),
		newHFFile("tokenizer_config.json", tokenizerConfig(family), false),
	}))

	add(HFModel, n.RemoteCode, "", map[string]any{"library_name": "transformers",
		"config": map[string]any{"architectures": []string{"TinyModel"}, "model_type": "tiny-remote"}},
		newHFCommit(n.RemoteCode, "Initial commit", day(5), []*HFFile{
			newHFFile(".gitattributes", gitattributes(n.RemoteCode), false),
			newHFFile("README.md", readme(n.RemoteCode, "A model whose code is in the repository."), false),
			newHFFile("config.json", []byte(fmt.Sprintf(`{
  "architectures": ["TinyModel"],
  "auto_map": {
    "AutoConfig": "configuration_tiny.TinyConfig",
    "AutoModel": "modeling_tiny.TinyModel"
  },
  "model_type": "tiny-remote",
  "hidden_size": 4,
  "fixture_family": %q
}
`, family)), false),
			newHFFile("configuration_tiny.py", []byte(remoteConfigPy(family)), false),
			newHFFile("modeling_tiny.py", []byte(remoteModelPy(family)), false),
			newHFFile("model.safetensors", safetensors(linearTensors(n.RemoteCode, 4)), true),
		}))

	gatedWeights := gpt2Tensors(n.Gated)
	add(HFModel, n.Gated, "manual", gpt2Card(gatedWeights), newHFCommit(n.Gated, "Initial commit", day(6), []*HFFile{
		newHFFile(".gitattributes", gitattributes(n.Gated), false),
		newHFFile("README.md", readme(n.Gated, "A gated tiny GPT-2: ask for access."), false),
		newHFFile("config.json", gpt2Config(family, 6), false),
		newHFFile("model.safetensors", safetensors(gatedWeights), true),
		newHFFile("tokenizer.json", tok, false),
		newHFFile("tokenizer_config.json", tokenizerConfig(family), false),
	}))

	// The parquet dataset: main has <split>.parquet at the top, which
	// datasets reads as the splits; refs/convert/parquet is a separate
	// history holding the same bytes where the Hub's converter puts them.
	split := func(name string, rows int) []byte {
		var rs []parquetRow
		for i := range rows {
			rs = append(rs, parquetRow{fmt.Sprintf("%s %s row %d", family, name, i), int64(i % 2)})
		}
		return parquetFile(rs)
	}
	train, test := split("train", 8), split("test", 4)
	parquet := add(HFDataset, n.Parquet, "", nil,
		newHFCommit(n.Parquet, "Initial commit", day(7), []*HFFile{
			newHFFile(".gitattributes", gitattributes(n.Parquet), false),
			newHFFile("README.md", readme(n.Parquet, "A tiny dataset of two parquet splits."), false),
			newHFFile("test.parquet", test, true),
			newHFFile("train.parquet", train, true),
		}))
	convert := newHFCommit(n.Parquet, "Update parquet files", day(8), []*HFFile{
		newHFFile(".gitattributes", gitattributes(n.Parquet), false),
		newHFFile("default/test/0000.parquet", test, true),
		newHFFile("default/train/0000.parquet", train, true),
	})
	parquet.commits = append(parquet.commits, convert) // a history of its own: no parent
	parquet.byID[convert.SHA] = convert
	parquet.refs["refs/convert/parquet"] = convert.SHA
	parquet.Legacy = n.LegacyDataset

	script := n.Script[strings.IndexByte(n.Script, '/')+1:]
	add(HFDataset, n.Script, "", nil, newHFCommit(n.Script, "Initial commit", day(9), []*HFFile{
		newHFFile(".gitattributes", gitattributes(n.Script), false),
		newHFFile("README.md", readme(n.Script, "A dataset with a loading script."), false),
		newHFFile("data.csv", []byte("text,label\n"+family+" one,0\n"+family+" two,1\n"), false),
		newHFFile(script+".py", []byte(loadingScriptPy(family)), false),
	}))

	many := []*HFFile{
		newHFFile(".gitattributes", gitattributes(n.Many), false),
		newHFFile("README.md", readme(n.Many, "A dataset of more files than a tree page holds."), false),
	}
	for i := range HFManyFiles {
		many = append(many, newHFFile(fmt.Sprintf("data/%04d.txt", i), []byte(fmt.Sprintf("%s line %d\n", family, i)), false))
	}
	add(HFDataset, n.Many, "", nil, newHFCommit(n.Many, "Initial commit", day(10), many))

	// The GGUF model: one LFS file, as the GGUF repositories of the Hub hold
	// their quantisations, and no config.json.
	add(HFModel, n.GGUF, "", map[string]any{"library_name": "gguf", "gguf": map[string]any{"architecture": "llama"}},
		newHFCommit(n.GGUF, "Initial commit", day(11), []*HFFile{
			newHFFile(".gitattributes", append(gitattributes(n.GGUF), "*.gguf filter=lfs diff=lfs merge=lfs -text\n"...), false),
			newHFFile("README.md", readme(n.GGUF, "A tiny llama in GGUF, for Ollama and llama.cpp."), false),
			newHFFile(HFGGUFFile, ggufModel(family), true),
		}))
	return repos
}

func remoteConfigPy(family string) string {
	return `# Remote code of the KissMirror fixture Hub (family ` + family + `).
from transformers import PretrainedConfig


class TinyConfig(PretrainedConfig):
    model_type = "tiny-remote"

    def __init__(self, hidden_size=4, **kwargs):
        self.hidden_size = hidden_size
        super().__init__(**kwargs)
`
}

func remoteModelPy(family string) string {
	return `# Remote code of the KissMirror fixture Hub (family ` + family + `).
import torch
from transformers import PreTrainedModel

from .configuration_tiny import TinyConfig


class TinyModel(PreTrainedModel):
    config_class = TinyConfig

    def __init__(self, config):
        super().__init__(config)
        self.linear = torch.nn.Linear(config.hidden_size, config.hidden_size)
        self.post_init()

    def _init_weights(self, module):
        pass

    def forward(self, x):
        return self.linear(x)
`
}

func loadingScriptPy(family string) string {
	return `# A dataset loading script of the KissMirror fixture Hub (family ` + family + `).
import csv

import datasets


class TinyScript(datasets.GeneratorBasedBuilder):
    def _info(self):
        return datasets.DatasetInfo(features=datasets.Features(
            {"text": datasets.Value("string"), "label": datasets.Value("int64")}))

    def _split_generators(self, dl_manager):
        path = dl_manager.download("data.csv")
        return [datasets.SplitGenerator(name=datasets.Split.TRAIN, gen_kwargs={"path": path})]

    def _generate_examples(self, path):
        with open(path, encoding="utf-8") as f:
            for i, row in enumerate(csv.DictReader(f)):
                yield i, {"text": row["text"], "label": int(row["label"])}
`
}
