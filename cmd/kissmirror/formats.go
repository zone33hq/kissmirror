package main

import (
	"runtime"

	"github.com/zone33hq/kissmirror/internal/buildinfo"
	"github.com/zone33hq/kissmirror/internal/format"
	"github.com/zone33hq/kissmirror/internal/format/apk"
	"github.com/zone33hq/kissmirror/internal/format/apt"
	"github.com/zone33hq/kissmirror/internal/format/hf"
	"github.com/zone33hq/kissmirror/internal/format/maven"
	"github.com/zone33hq/kissmirror/internal/format/npm"
	"github.com/zone33hq/kissmirror/internal/format/oci"
	"github.com/zone33hq/kissmirror/internal/format/pypi"
	"github.com/zone33hq/kissmirror/internal/format/raw"
	"github.com/zone33hq/kissmirror/internal/format/rpm"
	"github.com/zone33hq/kissmirror/internal/format/tunnel"
	"github.com/zone33hq/kissmirror/internal/guides"
	"github.com/zone33hq/kissmirror/internal/metrics"
)

// newFormats builds one handler per repository format, keyed by the name the
// configuration uses. A repo whose format is missing here is refused by
// server.New at start, not answered with a 404 in production.
//
// This is the one place a format is added to the binary.
func newFormats(deps format.Deps) map[string]format.Format {
	out := map[string]format.Format{}
	for _, f := range []format.Format{
		pypi.New(deps),
		raw.New(deps),
		oci.New(deps),
		npm.New(deps),
		apt.New(deps),
		apk.New(deps),
		rpm.New(deps),
		maven.New(deps),
		hf.New(deps),
		tunnel.New(deps),
	} {
		out[f.Name()] = f
	}
	return out
}

// newGuides is the registry of every format's integration guides (§11.7),
// which the server serves and `client-config` prints.
func newGuides(formats map[string]format.Format) *guides.Registry {
	reg := guides.New()
	for _, f := range formats {
		for _, t := range f.Guides() {
			reg.Add(f.Name(), t)
		}
	}
	return reg
}

// registerBuildInfo publishes what this binary is (spec §11.4). It is a
// property of the process, not of the engine, so it is registered here.
func registerBuildInfo(reg *metrics.Registry) {
	reg.Func("kissmirror_build_info", "What this binary is.", "gauge", []string{"version", "goversion"},
		func() []metrics.Sample {
			return []metrics.Sample{{Labels: []string{buildinfo.Version, runtime.Version()}, Value: 1}}
		})
}
