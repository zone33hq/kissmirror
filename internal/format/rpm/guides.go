package rpm

import (
	"embed"
	"errors"
	"fmt"
	"slices"
	"strings"
	"text/template"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/guides"
)

// The guide templates are embedded, so that an instance in an air gap serves
// its own documentation. They are text templates, as the other formats'
// are: what they render is a command or a file a user copies, and escaping
// belongs to the page that shows it.
//
//go:embed guides/*.tmpl
var guideFiles embed.FS

// snippetSpec declares one unit of a guide. The identifiers are the fixed
// vocabulary the client matrix runs (rpm spec §7, §8.2).
type snippetSpec struct{ id, title, lang string }

type guideSpec struct {
	env, title string
	snippets   []snippetSpec
}

// distroSnippets are the snippets of a distribution's guide: its rewrite
// and the check.
func distroSnippets(env, what string) []snippetSpec {
	return []snippetSpec{
		{id: "repos." + env, title: "Point " + what + " at the mirror", lang: "bash"},
		{id: "dnf.check", title: "Check that every enabled repository goes through the mirror", lang: "bash"},
	}
}

// repoFileSnippet is the snippet of a third-party repository's guide: its
// repository file, written through the mirror.
func repoFileSnippet(env, what string) []snippetSpec {
	return []snippetSpec{{id: env + ".repo", title: "Add " + what + " through the mirror", lang: "bash"}}
}

// specs are the environments of rpm spec §7, in the order the index lists
// them.
var specs = []guideSpec{
	{env: "rocky", title: "Rocky Linux", snippets: distroSnippets("rocky", "Rocky Linux's repositories")},
	{env: "almalinux", title: "AlmaLinux", snippets: distroSnippets("almalinux", "AlmaLinux's repositories")},
	{env: "centos-stream", title: "CentOS Stream", snippets: distroSnippets("centos-stream", "CentOS Stream's repositories")},
	{env: "fedora", title: "Fedora", snippets: distroSnippets("fedora", "Fedora's repositories")},
	{env: "oracle", title: "Oracle Linux", snippets: distroSnippets("oracle", "Oracle Linux's repositories")},
	{env: "ubi", title: "Red Hat Universal Base Image", snippets: distroSnippets("ubi", "the UBI repositories")},
	{env: "amazonlinux", title: "Amazon Linux 2023", snippets: distroSnippets("amazonlinux", "Amazon Linux's repositories")},
	{env: "epel", title: "EPEL", snippets: []snippetSpec{
		{id: "repos.epel", title: "Install EPEL and point it at the mirror", lang: "bash"},
	}},
	{env: "dockerfile", title: "Dockerfile", snippets: []snippetSpec{
		{id: "dockerfile.rocky", title: "A Rocky Linux image", lang: "dockerfile"},
		{id: "dockerfile.almalinux", title: "An AlmaLinux image", lang: "dockerfile"},
		{id: "dockerfile.fedora", title: "A Fedora image", lang: "dockerfile"},
		{id: "dockerfile.ubi", title: "A UBI image", lang: "dockerfile"},
		{id: "dockerfile.amazonlinux", title: "An Amazon Linux 2023 image", lang: "dockerfile"},
	}},
	{env: "docker-ce-rpm", title: "Docker Engine (RPM)", snippets: repoFileSnippet("docker-ce-rpm", "Docker's repository")},
	{env: "microsoft-rpm", title: "Microsoft packages (RPM)", snippets: repoFileSnippet("microsoft-rpm", "Microsoft's repository")},
	{env: "postgresql-rpm", title: "PostgreSQL (PGDG, RPM)", snippets: repoFileSnippet("postgresql-rpm", "the PGDG repository")},
	{env: "nodesource-rpm", title: "Node.js (NodeSource, RPM)", snippets: repoFileSnippet("nodesource-rpm", "NodeSource's repository")},
	{env: "hashicorp", title: "HashiCorp", snippets: repoFileSnippet("hashicorp", "HashiCorp's repository")},
	// The GPU software stacks (AI spec §4, §9.1).
	{env: "cuda-rpm", title: "NVIDIA CUDA (RPM)", snippets: repoFileSnippet("cuda-rpm", "NVIDIA's CUDA repository")},
	{env: "nvidia-container-toolkit-rpm", title: "NVIDIA Container Toolkit (RPM)", snippets: repoFileSnippet("nvidia-container-toolkit-rpm", "NVIDIA's container toolkit repository")},
	{env: "rocm-rpm", title: "AMD ROCm (RPM)", snippets: repoFileSnippet("rocm-rpm", "AMD's ROCm repository")},
	{env: "private", title: "A company RPM repository", snippets: []snippetSpec{
		{id: "repos.private", title: "Add the repository and its key", lang: "bash"},
	}},
}

// Templates are the rpm guides of §7, one per environment.
func Templates() []guides.Template {
	out := make([]guides.Template, 0, len(specs))
	for _, s := range specs {
		out = append(out, newGuideTemplate(s))
	}
	return out
}

type guideTemplate struct {
	spec guideSpec
	tmpl *template.Template
}

// commonFile holds the blocks every environment's template may use: the
// pitfalls §7 gives every guide, and the check.
const commonFile = "guides/common.tmpl"

// newGuideTemplate parses an environment's template file, with the common
// blocks. A template that does not parse is a programming error caught by
// the package's tests.
func newGuideTemplate(s guideSpec) *guideTemplate {
	t := template.New(s.env)
	for _, name := range []string{commonFile, "guides/" + s.env + ".tmpl"} {
		body, err := guideFiles.ReadFile(name)
		if err != nil {
			panic(fmt.Sprintf("rpm: guide %s: %v", s.env, err))
		}
		if t, err = t.Parse(string(body)); err != nil {
			panic(fmt.Sprintf("rpm: guide %s: %v", s.env, err))
		}
	}
	return &guideTemplate{spec: s, tmpl: t}
}

func (g *guideTemplate) Env() string   { return g.spec.env }
func (g *guideTemplate) Title() string { return g.spec.title }

// Render produces the guide for one instance and one repo.
func (g *guideTemplate) Render(d guides.Data) (guides.Guide, error) {
	v, err := newView(d)
	if err != nil {
		return guides.Guide{}, err
	}
	out := guides.Guide{Format: config.FormatRPM, Env: g.spec.env, Title: g.spec.title}
	if out.Purpose, err = g.block("purpose", v); err != nil {
		return guides.Guide{}, err
	}
	if out.Check, err = g.block("check", v); err != nil {
		return guides.Guide{}, err
	}
	pitfalls, err := g.block("pitfalls", v)
	if err != nil {
		return guides.Guide{}, err
	}
	for _, line := range strings.Split(pitfalls, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			out.Pitfalls = append(out.Pitfalls, line)
		}
	}
	for _, s := range g.spec.snippets {
		body, err := g.block("snippet:"+s.id, v)
		if err != nil {
			return guides.Guide{}, err
		}
		if body == "" {
			return guides.Guide{}, fmt.Errorf("rpm: guide %s: snippet %s is empty", g.spec.env, s.id)
		}
		out.Snippets = append(out.Snippets, guides.Snippet{ID: s.id, Title: s.title, Lang: s.lang, Body: body})
	}
	return out, nil
}

// block executes one named block of the environment's template.
func (g *guideTemplate) block(name string, v view) (string, error) {
	t := g.tmpl.Lookup(name)
	if t == nil {
		return "", fmt.Errorf("rpm: guide %s: no block %q", g.spec.env, name)
	}
	var b strings.Builder
	if err := t.Execute(&b, v); err != nil {
		return "", fmt.Errorf("rpm: guide %s: %s: %w", g.spec.env, name, err)
	}
	return strings.Trim(b.String(), "\n"), nil
}

// upstreamRepo is a catalogue entry a guide rewrites a client to (§5.1):
// its default name, its preset, the host clients use without the mirror,
// and the sed -E expressions of its rewrite, whose replacement puts the
// mirror where mirrorMark is.
type upstreamRepo struct {
	name, preset, host, what string
	rewrite                  []string
}

// mirrorMark stands for the mirror's URL of the repo in a rewrite.
const mirrorMark = "\x00mirror\x00"

// centosRepos are CentOS Stream's repositories, by the name its metalinks
// give them and their directory on mirror.stream.centos.org.
var centosRepos = [][2]string{
	{"baseos", "BaseOS"}, {"appstream", "AppStream"}, {"crb", "CRB"},
	{"highavailability", "HighAvailability"}, {"nfv", "NFV"}, {"rt", "RT"}, {"resilientstorage", "ResilientStorage"},
}

// upstreamRepos are the catalogue entries of §5.1, by the guide's
// environment. The rewrites were checked against the repository files of
// rockylinux/rockylinux:9 and :10, almalinux:9 and :10,
// quay.io/centos/centos:stream9 and :stream10, fedora:43 and :44,
// oraclelinux:9, ubi9 and ubi10, amazonlinux:2023 and epel-release 9 and
// 10 on 2026-09-26 (§7).
var upstreamRepos = map[string]upstreamRepo{
	// Rocky ships each section's baseurl commented out, on
	// http://dl.rockylinux.org/$contentdir/, beside its mirrorlist.
	"rocky": {name: "rocky", preset: "dl.rockylinux.org", host: "dl.rockylinux.org", what: "Rocky Linux", rewrite: []string{
		`s|^mirrorlist=|#mirrorlist=|`,
		`s|^#?baseurl=https?://dl\.rockylinux\.org/\$contentdir/|baseurl=` + mirrorMark + `/|`,
	}},
	// AlmaLinux ships "# baseurl=" on repo.almalinux.org for its
	// repositories, and on vault.almalinux.org for their debuginfo and
	// source, which stay there.
	"almalinux": {name: "almalinux", preset: "repo.almalinux.org", host: "repo.almalinux.org", what: "AlmaLinux", rewrite: []string{
		`s|^mirrorlist=|#mirrorlist=|`,
		`s|^# ?baseurl=https?://repo\.almalinux\.org/almalinux/|baseurl=` + mirrorMark + `/|`,
		`s|^# ?baseurl=(https://vault\.almalinux\.org/)|baseurl=\1|`,
	}},
	// CentOS Stream ships metalinks only: each repository's metalink
	// becomes the baseurl of its directory; those of the debuginfo and
	// source repositories are commented out.
	"centos-stream": {name: "centos-stream", preset: "mirror.stream.centos.org", host: "mirror.stream.centos.org", what: "CentOS Stream", rewrite: centosRewrite()},
	// Fedora ships "#baseurl=" on download.example beside its metalink.
	// Rawhide's has a double slash, which the last expression folds.
	"fedora": {name: "fedora", preset: "dl.fedoraproject.org", host: "dl.fedoraproject.org", what: "Fedora", rewrite: []string{
		`s|^metalink=|#metalink=|`,
		`s|^#baseurl=https?://download\.example/pub/fedora/linux/|baseurl=` + mirrorMark + `/|`,
		`/^baseurl=/s|([^:/])//+|\1/|g`,
	}},
	// epel-release writes "#baseurl=" on download.example too.
	"epel": {name: "epel", preset: "dl.fedoraproject.org-epel", host: "dl.fedoraproject.org", what: "EPEL", rewrite: []string{
		`s|^metalink=|#metalink=|`,
		`s|^#baseurl=https?://download\.example/pub/epel/|baseurl=` + mirrorMark + `/|`,
	}},
	// Oracle Linux's baseurls name yum$ociregion.$ocidomain, which is
	// yum.oracle.com outside Oracle's cloud.
	"oracle": {name: "oracle", preset: "yum.oracle.com", host: "yum.oracle.com", what: "Oracle Linux", rewrite: []string{
		`s|^baseurl=https?://yum[^/]*/repo/OracleLinux/|baseurl=` + mirrorMark + `/|`,
	}},
	// UBI writes "baseurl = " with spaces, and every section, disabled ones
	// included, on cdn-ubi.redhat.com.
	"ubi": {name: "ubi", preset: "cdn-ubi.redhat.com", host: "cdn-ubi.redhat.com", what: "UBI", rewrite: []string{
		`s|^(baseurl *= *)https?://cdn-ubi\.redhat\.com/content/public/ubi/dist/|\1` + mirrorMark + `/|`,
	}},
	// Amazon Linux's are mirrorlists the guide resolves (amazonlinux.tmpl).
	"amazonlinux":    {name: "amazonlinux", preset: "cdn.amazonlinux.com", host: "cdn.amazonlinux.com", what: "Amazon Linux"},
	"docker-ce-rpm":  {name: "docker-ce-rpm", preset: "download.docker.com-rpm", host: "download.docker.com", what: "Docker's repository"},
	"microsoft-rpm":  {name: "microsoft-rpm", preset: "packages.microsoft.com-rpm", host: "packages.microsoft.com", what: "Microsoft's repository"},
	"postgresql-rpm": {name: "postgresql-rpm", preset: "download.postgresql.org", host: "download.postgresql.org", what: "The PGDG repository"},
	"nodesource-rpm": {name: "nodesource-rpm", preset: "rpm.nodesource.com", host: "rpm.nodesource.com", what: "NodeSource's repository"},
	"hashicorp":      {name: "hashicorp", preset: "rpm.releases.hashicorp.com", host: "rpm.releases.hashicorp.com", what: "HashiCorp's repository"},
	// AI spec §4.
	"cuda-rpm":                     {name: "cuda-rpm", preset: "developer.download.nvidia.com-rpm", host: "developer.download.nvidia.com", what: "NVIDIA's CUDA repository"},
	"nvidia-container-toolkit-rpm": {name: "nvidia-container-toolkit-rpm", preset: "nvidia.github.io-rpm", host: "nvidia.github.io", what: "NVIDIA's container toolkit repository"},
	"rocm-rpm":                     {name: "rocm-rpm", preset: "repo.radeon.com-rpm", host: "repo.radeon.com", what: "AMD's ROCm repository"},
}

// centosRewrite is CentOS Stream's rewrite: a metalink names its repository
// as repo=centos-<name>-$stream, and its directory is <Name>; extras-common
// is the Extras SIG's, under SIGs/.
func centosRewrite() []string {
	var out []string
	for _, r := range centosRepos {
		out = append(out, `s|^metalink=.*[?&]repo=centos-`+r[0]+`-\$stream&.*|baseurl=`+mirrorMark+`/$stream/`+r[1]+`/$basearch/os/|`)
	}
	return append(out,
		`s|^metalink=.*[?&]repo=centos-extras-sig-extras-common-\$stream&.*|baseurl=`+mirrorMark+`/SIGs/$stream/extras/$basearch/extras-common/|`,
		`s|^metalink=|#metalink=|`)
}

// view is what a guide template sees: every string a user copies, built
// here so that no template assembles a URL or a sed expression itself.
type view struct {
	Host     string // scheme://host[:port], no trailing slash
	Repo     string // the repo the guide is for
	Mirror   string // Host/Repo
	Insecure bool   // plain http

	// R holds a view of every catalogue entry a guide may rewrite to, by
	// its environment (§5.1): rocky, centos-stream, docker-ce-rpm.
	R map[string]repoView

	// Private is the repo a company repository is served by: the guide's
	// own repo when it is none of the catalogue's, "" otherwise, and the
	// snippet then asks for its name (§5.3).
	Private string
}

// repoView is one catalogue entry as a guide names it.
type repoView struct {
	// Name is the repo: the catalogue's name, or the guide's own repo's
	// when it is on the entry's preset.
	Name string
	// Has says whether the configuration lists it: a repo exists only when
	// listed (defaults spec §8), and a guide rewrites nothing to a repo that
	// would answer 404; Note is then the comment a snippet carries instead,
	// naming the line to add under repos:.
	Has  bool
	Note string
	URL  string // Host/Name
	// Sed are the -e arguments of the rewrite for a command run as it is,
	// the mirror spelled out; SedBuild the same for a Dockerfile, the
	// mirror taken from $DNF_MIRROR.
	Sed, SedBuild string
}

// entryRepo is the repo of a catalogue entry: the guide's own repo when it
// is on the entry's preset, the catalogue's name otherwise.
func entryRepo(repo *config.Repo, u upstreamRepo) string {
	if slices.ContainsFunc(repo.Upstreams, func(up *config.Upstream) bool { return up.Preset == u.preset }) {
		return repo.Name
	}
	return u.name
}

// listed reports whether the configuration has the rpm repo name. Without a
// configuration to look in (d.Lookup nil) every repo counts as listed, and
// the guide is the one of a catalogue that has them all.
func listed(d guides.Data, name string) bool {
	if d.Lookup == nil {
		return true
	}
	r := d.Lookup(name)
	return r != nil && r.Format == config.FormatRPM
}

func newView(d guides.Data) (view, error) {
	if d.Repo == nil {
		return view{}, errors.New("rpm: the guide has no repo")
	}
	host := strings.TrimSuffix(d.Host, "/")
	v := view{Host: host, Repo: d.Repo.Name, Mirror: host + "/" + d.Repo.Name, Insecure: d.Insecure, R: map[string]repoView{}}
	private := true
	for env, u := range upstreamRepos {
		rv := repoView{Name: entryRepo(d.Repo, u)}
		rv.URL, rv.Has = host+"/"+rv.Name, listed(d, rv.Name)
		if rv.Name == d.Repo.Name {
			private = false
		}
		if !rv.Has {
			rv.Note = fmt.Sprintf("%s stays on %s: add %s: under repos: to mirror it.", u.what, u.host, rv.Name)
		} else if len(u.rewrite) > 0 {
			rv.Sed = sedArgs(u.rewrite, "'", rv.URL)
			rv.SedBuild = sedArgs(u.rewrite, `"`, "${DNF_MIRROR}/"+rv.Name)
		}
		v.R[env] = rv
	}
	if private {
		v.Private = d.Repo.Name
	}
	return v, nil
}

// sedArgs writes the -e arguments of a rewrite: in single quotes for a
// command, the mirror spelled out; in double quotes for a Dockerfile, where
// the shell expands the mirror's variable, so every "\", "$", "`" and '"'
// of the expressions themselves is escaped from it.
func sedArgs(exprs []string, quote, mirror string) string {
	var b strings.Builder
	for i, e := range exprs {
		if i > 0 {
			b.WriteString(" ")
		}
		if quote == `"` {
			e = strings.NewReplacer(`\`, `\\`, `$`, `\$`, "`", "\\`", `"`, `\"`).Replace(e)
		}
		b.WriteString("-e " + quote + strings.ReplaceAll(e, mirrorMark, mirror) + quote)
	}
	return b.String()
}
