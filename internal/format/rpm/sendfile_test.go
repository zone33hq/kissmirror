package rpm

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/zone33hq/kissmirror/internal/cache"
)

// readerFromRecorder is a ResponseWriter with a ReadFrom that records the
// source it was handed: what the kernel would be given for sendfile.
type readerFromRecorder struct {
	*httptest.ResponseRecorder
	source io.Reader
}

func (s *readerFromRecorder) ReadFrom(src io.Reader) (int64, error) {
	s.source = src
	return io.Copy(s.ResponseRecorder, src)
}

// Hits keep sendfile (rpm spec §9, acceptance 5): a package file and an
// index file, served as the engine serves every file, and repomd.xml,
// served through anchorWriter, whose ReadFrom hands the store's file on.
func TestHitsKeepSendfile(t *testing.T) {
	g := newRig(t, rigOptions{})
	b := g.up().publish(t, g1())
	g.makecache(g1(), b)
	p := pkgPath(g1(), helloR1)
	g.want(p, http.StatusOK, "", cache.Miss)
	for _, path := range []string{p, b.primary, baseOS + repomdRel} {
		spy := &readerFromRecorder{ResponseRecorder: httptest.NewRecorder()}
		g.fmt.Handler(g.repo).ServeHTTP(spy, httptest.NewRequest(http.MethodGet, "/"+path, nil))
		if spy.Code != http.StatusOK || spy.Header().Get(cache.CacheHeader) != string(cache.Hit) {
			t.Fatalf("%s: %d %s", path, spy.Code, spy.Header().Get(cache.CacheHeader))
		}
		src := spy.source
		if lr, ok := src.(*io.LimitedReader); ok {
			src = lr.R
		}
		if _, ok := src.(*os.File); !ok {
			t.Errorf("%s: the response writer was given a %T, not the file: sendfile is lost", path, spy.source)
		}
	}
}
