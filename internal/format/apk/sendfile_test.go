package apk

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/jonhicks/kissmirror/internal/cache"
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

// Hits keep sendfile (apk spec §9, acceptance 5; the step-1 test extended to
// an .apk): a package file, served as the engine serves every file, and an
// index, served through indexWriter, whose ReadFrom hands the store's file
// on.
func TestHitsKeepSendfile(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	u.publish(t, g1())
	g.update(g1())
	pkgPath := file(g1(), helloR0)
	g.want(pkgPath, http.StatusOK, "", cache.Miss)
	for _, p := range []string{pkgPath, indexPath(mainDir)} {
		spy := &readerFromRecorder{ResponseRecorder: httptest.NewRecorder()}
		g.fmt.Handler(g.repo).ServeHTTP(spy, httptest.NewRequest(http.MethodGet, "/"+p, nil))
		if spy.Code != http.StatusOK || spy.Header().Get(cache.CacheHeader) != string(cache.Hit) {
			t.Fatalf("%s: %d %s", p, spy.Code, spy.Header().Get(cache.CacheHeader))
		}
		src := spy.source
		if lr, ok := src.(*io.LimitedReader); ok {
			src = lr.R
		}
		if _, ok := src.(*os.File); !ok {
			t.Errorf("%s: the response writer was given a %T, not the file: sendfile is lost", p, spy.source)
		}
	}
}
