package fixture_test

import (
	"net/http"
	"strconv"
	"testing"

	"github.com/jonhicks/kissmirror/test/e2e/fixture"
)

// Every fixture keeps what it was sent besides the path, so that the matrix
// can assert that a client's token never reached an upstream (auth spec
// §6.4, acceptance criterion 9): a header's value, the password of Basic
// authentication decoded, and the query string.
func TestFixturesRecordWhatTheyWereSent(t *testing.T) {
	const secret = "km_ci_0123456789abcdefghijklmnopqrstuvwxyzABCDEFG"
	type sender interface {
		URL() string
		Containing(s string) []string
	}
	for name, f := range map[string]sender{
		"pypi": fixture.Start(t, fixture.Options{Families: []string{"hdr"}, Raw: true}),
		"npm":  fixture.StartNPM(t, fixture.NPMOptions{Families: []string{"hdr"}}),
		"oci":  fixture.StartRegistry(t, fixture.RegistryOptions{Families: []string{"hdr"}}),
		"apt":  fixture.StartAPT(t, fixture.APTOptions{Families: []string{"hdr"}}),
	} {
		// Each way of sending it carries a secret of its own, so that one
		// recorded way cannot stand for another.
		for i, send := range []func(*http.Request, string){
			func(r *http.Request, s string) { r.SetBasicAuth("token", s) },
			func(r *http.Request, s string) { r.Header.Set("Authorization", "Bearer "+s) },
			func(r *http.Request, s string) { r.Header.Set("Cookie", "session="+s) },
			func(r *http.Request, s string) { r.URL.RawQuery = "token=" + s },
		} {
			secret := secret + strconv.Itoa(i)
			req, err := http.NewRequest(http.MethodGet, f.URL()+"/anything", nil)
			if err != nil {
				t.Fatal(err)
			}
			send(req, secret)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			got := f.Containing(secret)
			if len(got) == 0 {
				t.Errorf("%s: a request carrying the secret left no trace (%v)", name, req.Header)
			}
		}
		if got := f.Containing(secret + "9"); len(got) != 0 {
			t.Errorf("%s: %v", name, got)
		}
		if got := f.Containing("never-sent"); len(got) != 0 {
			t.Errorf("%s: %v", name, got)
		}
	}
}
