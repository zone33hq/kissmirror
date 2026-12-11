# Vendored: github.com/xi2/xz

This directory is github.com/xi2/xz at commit 48954b6210f8 (module version
v0.0.0-20171230120015-48954b6210f8, its last commit, 2017-12-30), copied from
the Go module cache into KissMirror as package internal/xz so that the apt
format can read xz indexes with one patch and no external dependency. Its
licence is unchanged: public domain (see LICENSE, kept verbatim, and AUTHORS).

Differences from upstream, all of them:

1. The patch, dec_stream.go, decBlockHeader: before the filter chain is
   built, `s.bcjsUsed` and `s.deltasUsed` are set to 0, so a Block reuses
   the BCJ and delta filter states of the previous Block (each is fully
   reset by xzDecBCJReset / xzDecDeltaReset before use) instead of
   allocating new ones that the decoder kept until the Stream ended. Upstream,
   a Stream of many small Blocks with delta or BCJ filters made the reader
   hold about 850 bytes per Block (three delta filters) for as long as it
   lived; with the patch it holds one set of filter states.

   ```diff
   @@ -620,6 +620,13 @@
    		props uint32
    	}{id: idLZMA2, props: props}
    	/*
   +	 * KissMirror patch: the previous Block's filters are done with, so
   +	 * this Block reuses their states (each is reset below) instead of
   +	 * allocating and keeping new ones until the Stream ends.
   +	 */
   +	s.bcjsUsed = 0
   +	s.deltasUsed = 0
   +	/*
    	 * Process the filter list and create s.chain, going from last
    	 * filter (LZMA2) to first filter
   ```

2. gofmt: doc.go's section headings ("Usage", "Implementation", "Speed",
   "Thanks", "Bug reports") gain the "# " that current gofmt gives doc
   comment headings. No other file changed under gofmt.

3. The tests (example_test.go, reader_test.go) import
   github.com/zone33hq/kissmirror/internal/xz instead of github.com/xi2/xz.
   They and testdata/ are kept as upstream has them: they run offline in
   about two seconds.

4. This section and the three below were added above the upstream README,
   which follows unchanged.

## Why vendored and not a dependency

The apt and RPM formats need to read xz-compressed indexes (apt's
`Packages.xz`, an RPM repository's xz-compressed metadata) and nothing else:
no compression. xi2/xz is a decoder only, about 3,000 lines of Go that
import nothing outside the standard library, and its upstream has had no
commit since 2017-12-30, so the patch above had nowhere to go. Copying it
in keeps `go.mod` free of an xz module and makes the patch, which bounds what
a hostile index can make the reader hold, part of the reviewed source.

## Licence

Public domain, as LICENSE says: XZ Embedded by Lasse Collin and Igor Pavlov,
ported to Go by Michael Cross. It is the one part of the repository that is
not under the Apache License 2.0; NOTICE and LICENSING.md say so.

## Test data

testdata/ is byte for byte the testdata of the upstream commit above. It is
read only by reader_test.go and example_test.go: no `go:embed` refers to it
and no other package reads it, so none of it is in the kissmirror binary.

- testdata/xz-utils/ holds test files of XZ Utils as xi2/xz took them, with
  their README, so they predate 2018. The two files added for the 2024
  XZ Utils 5.6.0 and 5.6.1 backdoor (CVE-2024-3094),
  `bad-3-corrupt_lzma2.xz` and `good-large_compressed.lzma`, are not among
  them, and this directory has no build script of any kind.
- testdata/other/ holds xi2/xz's own files. Its history does not say how
  `random-1mb.xz` and `zeros-100mb.xz` were made; reader_test.go checks what
  they decompress to by md5. `zeros-100mb.xz` is 100,000,000 zero bytes, and
  `head -c 100000000 /dev/zero | xz` makes an equivalent file.
  `random-1mb.xz` is 1,000,000 bytes of random data, stored almost
  uncompressed; `head -c 1000000 /dev/urandom | xz` makes a file of the same
  shape, whose md5 in reader_test.go must then be updated.

---

# Xz

Package xz implements XZ decompression natively in Go.

Documentation at <https://godoc.org/github.com/xi2/xz>.

Download and install with `go get github.com/xi2/xz`.

If you need compression as well as decompression, you might want to
look at <https://github.com/ulikunitz/xz>.
