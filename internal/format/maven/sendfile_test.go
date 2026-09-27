package maven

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

// Hits keep sendfile (maven spec §9, acceptance 6): an artifact and its
// checksum file, served as the engine serves every file, and metadata,
// served through ageWriter, whose ReadFrom hands the store's file on.
func TestHitsKeepSendfile(t *testing.T) {
	g := newRig(t, rigOptions{})
	g.up().publish(lang3Jar, jarBody, "sha1")
	g.up().put(lang3Meta, metaG1)
	g.want(lang3Jar, http.StatusOK, "", cache.Miss)
	g.want(lang3Meta, http.StatusOK, "", cache.Miss)
	for _, p := range []string{lang3Jar, lang3Jar + ".sha1", lang3Meta} {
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
