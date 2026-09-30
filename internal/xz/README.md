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

4. This section was added above the upstream README, which follows
   unchanged.

---

# Xz

Package xz implements XZ decompression natively in Go.

Documentation at <https://godoc.org/github.com/xi2/xz>.

Download and install with `go get github.com/xi2/xz`.

If you need compression as well as decompression, you might want to
look at <https://github.com/ulikunitz/xz>.
