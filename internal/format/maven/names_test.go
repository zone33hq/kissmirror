package maven

import (
	"testing"

	"github.com/zone33hq/kissmirror/internal/config"
)

// A names entry in the groupId:artifactId form on a maven upstream is
// warned about (maven spec §5.3): pins match paths. So is a dotted group
// with no "/" (com.acme.*), which matches no path either. Path entries,
// "*", and other formats' upstreams, say nothing.
func TestNameWarnings(t *testing.T) {
	up := func(name string, names ...string) *config.Upstream {
		return &config.Upstream{Name: name, Names: names}
	}
	cfg := &config.Config{Repos: []*config.Repo{
		{Name: "maven-central", Format: config.FormatMaven, Upstreams: []*config.Upstream{
			up("company", "com/acme/*", "com.acme:*", "org.acme:widget", "com.acme.*", "net.acme", "*"), up("central")}},
		{Name: "npm", Format: config.FormatNPM, Upstreams: []*config.Upstream{up("npmjs", "@acme:x")}},
		{Name: "google", Format: config.FormatMaven, Upstreams: []*config.Upstream{up("google", "androidx/*")}},
	}}
	got := NameWarnings(cfg)
	want := []NameWarning{
		{"maven-central", `the maven-central repo's upstream company lists "com.acme:*" in names: pins on a maven repo match paths, such as com/acme/*, so this entry matches no file`},
		{"maven-central", `the maven-central repo's upstream company lists "org.acme:widget" in names: pins on a maven repo match paths, such as org/acme/widget/*, so this entry matches no file`},
		{"maven-central", `the maven-central repo's upstream company lists "com.acme.*" in names: pins on a maven repo match paths, such as com/acme/*, so this entry matches no file`},
		{"maven-central", `the maven-central repo's upstream company lists "net.acme" in names: pins on a maven repo match paths, such as net/acme/*, so this entry matches no file`},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("warning %d: %+v, want %+v", i, got[i], want[i])
		}
	}
}
