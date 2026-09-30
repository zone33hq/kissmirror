package apt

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
// vocabulary the client matrix runs (apt spec §9.1).
type snippetSpec struct{ id, title, lang string }

type guideSpec struct {
	env, title string
	snippets   []snippetSpec
}

// specs are the environments of apt spec §9.1, in the order the index lists
// them: the two distributions, the Dockerfile, then the third-party
// repositories. The snippets "with a token" for a closed repo (auth spec
// §11) come after the others: apt.auth, the credentials file every source
// of this instance uses, for the distributions, whose sed needs nothing
// more; a .token variant of every other snippet, which writes that file as
// well, or takes the token as a BuildKit secret.
var specs = []guideSpec{
	{env: "debian", title: "Debian", snippets: []snippetSpec{
		{id: "debian.sources", title: "Debian 12 and later: debian.sources", lang: "bash"},
		{id: "sources.list.debian", title: "The one-line form: sources.list", lang: "bash"},
		{id: "apt.check", title: "Check that every source goes through the mirror", lang: "bash"},
		{id: "apt.auth", title: "With a token: the credentials file, before apt-get update", lang: "bash"},
	}},
	{env: "ubuntu", title: "Ubuntu", snippets: []snippetSpec{
		{id: "ubuntu.sources", title: "Ubuntu 24.04 and later: ubuntu.sources", lang: "bash"},
		{id: "sources.list.ubuntu", title: "Ubuntu 22.04: sources.list", lang: "bash"},
		{id: "apt.check", title: "Check that every source goes through the mirror", lang: "bash"},
		{id: "apt.auth", title: "With a token: the credentials file, before apt-get update", lang: "bash"},
	}},
	{env: "dockerfile", title: "Dockerfile", snippets: []snippetSpec{
		{id: "dockerfile.debian", title: "A Debian image", lang: "dockerfile"},
		{id: "dockerfile.ubuntu", title: "An Ubuntu image", lang: "dockerfile"},
		{id: "dockerfile.debian.token", title: "With a token: a Debian image, with a BuildKit secret", lang: "dockerfile"},
		{id: "dockerfile.ubuntu.token", title: "With a token: an Ubuntu image, with a BuildKit secret", lang: "dockerfile"},
	}},
	{env: "docker-ce", title: "Docker's apt repository", snippets: []snippetSpec{
		{id: "docker-ce.sources", title: "The key and docker.sources", lang: "bash"},
		{id: "docker-ce.sources.token", title: "With a token: the credentials, the key and docker.sources", lang: "bash"},
	}},
	{env: "microsoft", title: "Microsoft's apt repository", snippets: []snippetSpec{
		{id: "microsoft.sources", title: "The key and microsoft-prod.sources", lang: "bash"},
		{id: "microsoft.sources.token", title: "With a token: the credentials, the key and microsoft-prod.sources", lang: "bash"},
	}},
	{env: "postgresql", title: "PostgreSQL's apt repository (PGDG)", snippets: []snippetSpec{
		{id: "postgresql.sources", title: "The key and pgdg.sources", lang: "bash"},
		{id: "postgresql.sources.token", title: "With a token: the credentials, the key and pgdg.sources", lang: "bash"},
	}},
	{env: "nodesource", title: "NodeSource", snippets: []snippetSpec{
		{id: "nodesource.sources", title: "The key and nodesource.sources", lang: "bash"},
		{id: "nodesource.sources.token", title: "With a token: the credentials, the key and nodesource.sources", lang: "bash"},
	}},
	{env: "ppa", title: "A Launchpad PPA", snippets: []snippetSpec{
		{id: "ppa.sources", title: "The key and the PPA's .sources file", lang: "bash"},
		{id: "ppa.sources.token", title: "With a token: the credentials, the key and the PPA's .sources file", lang: "bash"},
	}},
	// The GPU software stacks (AI spec §4, §9.1).
	{env: "cuda", title: "NVIDIA CUDA", snippets: []snippetSpec{
		{id: "cuda.sources", title: "The key and cuda.sources", lang: "bash"},
		{id: "cuda.sources.token", title: "With a token: the credentials, the key and cuda.sources", lang: "bash"},
	}},
	{env: "nvidia-container-toolkit", title: "NVIDIA Container Toolkit", snippets: []snippetSpec{
		{id: "nvidia-container-toolkit.sources", title: "The key and nvidia-container-toolkit.sources", lang: "bash"},
		{id: "nvidia-container-toolkit.sources.token", title: "With a token: the credentials, the key and nvidia-container-toolkit.sources", lang: "bash"},
	}},
	{env: "rocm", title: "AMD ROCm", snippets: []snippetSpec{
		{id: "rocm.sources", title: "The key and rocm.sources", lang: "bash"},
		{id: "rocm.sources.token", title: "With a token: the credentials, the key and rocm.sources", lang: "bash"},
	}},
}

// Templates are the apt guides of §9.1, one per environment.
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
// pitfalls §9.1 gives every guide.
const commonFile = "guides/common.tmpl"

// newGuideTemplate parses an environment's template file, with the common
// blocks. A template that does not parse is a programming error caught by
// the package's tests.
func newGuideTemplate(s guideSpec) *guideTemplate {
	t := template.New(s.env)
	for _, name := range []string{commonFile, "guides/" + s.env + ".tmpl"} {
		body, err := guideFiles.ReadFile(name)
		if err != nil {
			panic(fmt.Sprintf("apt: guide %s: %v", s.env, err))
		}
		if t, err = t.Parse(string(body)); err != nil {
			panic(fmt.Sprintf("apt: guide %s: %v", s.env, err))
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
	out := guides.Guide{Format: config.FormatAPT, Env: g.spec.env, Title: g.spec.title}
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
			return guides.Guide{}, fmt.Errorf("apt: guide %s: snippet %s is empty", g.spec.env, s.id)
		}
		out.Snippets = append(out.Snippets, guides.Snippet{ID: s.id, Title: s.title, Lang: s.lang, Body: body})
	}
	return out, nil
}

// block executes one named block of the environment's template.
func (g *guideTemplate) block(name string, v view) (string, error) {
	t := g.tmpl.Lookup(name)
	if t == nil {
		return "", fmt.Errorf("apt: guide %s: no block %q", g.spec.env, name)
	}
	var b strings.Builder
	if err := t.Execute(&b, v); err != nil {
		return "", fmt.Errorf("apt: guide %s: %s: %w", g.spec.env, name, err)
	}
	return strings.Trim(b.String(), "\n"), nil
}

// view is what a guide template sees: every string a user copies, built
// here so that no template assembles a URL or a sed expression itself.
type view struct {
	Host     string // scheme://host[:port], no trailing slash
	Repo     string // the repo the guide is for
	Mirror   string // Host/Repo: the repo's URL, what a sources file names
	Insecure bool   // plain http

	// Debian and Ubuntu are the repos a distribution's sources file is
	// rewritten to (§5.1: one repo per host a sources file names).
	Debian, Ubuntu distro

	// DebianHas and UbuntuHas say which of the distribution's repos the
	// configuration lists: its archive and the archive's companions. They
	// exist only when listed (defaults spec §8), so the sed leaves the line
	// of a repo that is not on its upstream, where packages, security
	// updates and the other architectures still come from, rather than
	// point apt at a repo that answers 404. The archive is always listed in
	// its own guide and its companions'; it may not be in a third party's,
	// whose card on the dashboard shows the Debian guide. DebianNotes and
	// UbuntuNotes are the one-line comments a snippet puts above its
	// command for each repo left out, saying which to list; DebianRepos and
	// UbuntuRepos name the repos the sed does rewrite to, DebianURLs and
	// UbuntuURLs their URLs, and DebianSends and UbuntuSends what goes to
	// each, for the prose ("" when the sed rewrites nothing).
	DebianHas, UbuntuHas     listedRepos
	DebianNotes, UbuntuNotes []string
	DebianRepos, UbuntuRepos string
	DebianURLs, UbuntuURLs   string
	DebianSends, UbuntuSends string

	// DebianSed and UbuntuSed are the sed expressions that rewrite the
	// distribution's hosts to the mirror, one "-e '...'" per line, for a
	// command run as it is; DebianSedBuild and UbuntuSedBuild are the same
	// with the mirror's host taken from $APT_MIRROR, for a Dockerfile. They
	// are empty when none of the distribution's repos is listed, and the
	// templates then write no sed: one with no expression would read the
	// file's name as its script.
	DebianSed, UbuntuSed           string
	DebianSedBuild, UbuntuSedBuild string

	// Token is the secret, or the <TOKEN> placeholder (auth spec §11). Tok
	// says that a template shared by a snippet and its .token variant is
	// rendering the variant (WithToken).
	Token string
	Tok   bool
}

// WithToken is the view for the .token variant of a snippet, rendered by
// the same template, so that the two cannot drift apart.
func (v view) WithToken() view {
	v.Tok = true
	return v
}

// distro names the repos of one distribution: its archive, its security
// archive and, for Ubuntu, the ports archive of the other architectures.
type distro struct{ Main, Security, Ports string }

// distroRepos names a distribution's repos the way the catalogue names its
// own: debian and debian-security; ubuntu, ubuntu-security and
// ubuntu-ports. When the guide is rendered for a repo of that distribution
// (one of its presets), the names are built from that repo's instead, less
// a -security or -ports suffix, so that the guide of any one of them names
// the same repos: a repo called mirror-debian gives mirror-debian and
// mirror-debian-security.
func distroRepos(repo *config.Repo, def string, presets ...string) distro {
	base := def
	for _, up := range repo.Upstreams {
		if slices.Contains(presets, up.Preset) {
			base = repo.Name
			for _, suffix := range []string{"-security", "-ports"} {
				if b, ok := strings.CutSuffix(base, suffix); ok && b != "" {
					base = b
					break
				}
			}
			break
		}
	}
	return distro{Main: base, Security: base + "-security", Ports: base + "-ports"}
}

// debianPresets and ubuntuPresets are the presets of each distribution's
// repos, the first its archive's (§5.1).
var (
	debianPresets = []string{"deb.debian.org", "deb.debian.org-security"}
	ubuntuPresets = []string{"archive.ubuntu.com", "security.ubuntu.com", "ports.ubuntu.com"}
)

// listedRepos says which of a distribution's repos are listed.
type listedRepos struct{ Main, Security, Ports bool }

// The notes a snippet carries for a repo that is not listed, one comment
// line each: what stays on the upstream, and the repo to list.
const (
	debianMainNote     = "The archive stays on deb.debian.org: add %s: under repos: to mirror it."
	ubuntuMainNote     = "The archive stays on archive.ubuntu.com: add %s: under repos: to mirror it."
	debianSecurityNote = "Security updates stay on Debian's own servers: add %s: under repos: to mirror them."
	ubuntuSecurityNote = "Security updates stay on security.ubuntu.com: add %s: under repos: to mirror them."
	ubuntuPortsNote    = "arm64 and the other ports stay on ports.ubuntu.com: add %s: under repos: to mirror them."
)

// listed reports whether the configuration has the apt repo name. Without a
// configuration to look in (d.Lookup nil) every repo counts as listed, and
// the guide is the one of a catalogue that has them all.
func listed(d guides.Data, name string) bool {
	if d.Lookup == nil {
		return true
	}
	r := d.Lookup(name)
	return r != nil && r.Format == config.FormatAPT
}

func newView(d guides.Data) (view, error) {
	if d.Repo == nil {
		return view{}, errors.New("apt: the guide has no repo")
	}
	host := strings.TrimSuffix(d.Host, "/")
	v := view{
		Host: host, Repo: d.Repo.Name, Mirror: host + "/" + d.Repo.Name, Insecure: d.Insecure, Token: d.Secret(),
		Debian: distroRepos(d.Repo, "debian", debianPresets...),
		Ubuntu: distroRepos(d.Repo, "ubuntu", ubuntuPresets...),
	}
	v.DebianHas = listedRepos{Main: listed(d, v.Debian.Main), Security: listed(d, v.Debian.Security)}
	v.UbuntuHas = listedRepos{Main: listed(d, v.Ubuntu.Main), Security: listed(d, v.Ubuntu.Security), Ports: listed(d, v.Ubuntu.Ports)}
	if !v.DebianHas.Main {
		v.DebianNotes = append(v.DebianNotes, fmt.Sprintf(debianMainNote, v.Debian.Main))
	}
	if !v.DebianHas.Security {
		v.DebianNotes = append(v.DebianNotes, fmt.Sprintf(debianSecurityNote, v.Debian.Security))
	}
	if !v.UbuntuHas.Main {
		v.UbuntuNotes = append(v.UbuntuNotes, fmt.Sprintf(ubuntuMainNote, v.Ubuntu.Main))
	}
	if !v.UbuntuHas.Security {
		v.UbuntuNotes = append(v.UbuntuNotes, fmt.Sprintf(ubuntuSecurityNote, v.Ubuntu.Security))
	}
	if !v.UbuntuHas.Ports {
		v.UbuntuNotes = append(v.UbuntuNotes, fmt.Sprintf(ubuntuPortsNote, v.Ubuntu.Ports))
	}
	v.DebianRepos, v.DebianURLs, v.DebianSends = prose(host, v.Debian.mirrored(v.DebianHas))
	v.UbuntuRepos, v.UbuntuURLs, v.UbuntuSends = prose(host, v.Ubuntu.mirrored(v.UbuntuHas))
	v.DebianSed = sedArgs(debianRewrites(v), "'", host, "  ")
	v.UbuntuSed = sedArgs(ubuntuRewrites(v), "'", host, "  ")
	v.DebianSedBuild = sedArgs(debianRewrites(v), `"`, "${APT_MIRROR}", "        ")
	v.UbuntuSedBuild = sedArgs(ubuntuRewrites(v), `"`, "${APT_MIRROR}", "        ")
	return v, nil
}

// rewrite is one host of a distribution's sources file and the repo it is
// rewritten to. from is an extended regular expression (sed -E) matching
// the URL up to its end, a white space or the end of the line, which it
// captures as group n so the replacement can put it back: the URL is a
// prefix of another archive's URL (…/debian of …/debian-security), and
// only the whole word may match. An optional trailing slash is dropped.
type rewrite struct {
	from, repo string
	n          int
}

// debianRewrites are Debian's archive and its security archive, under the
// names Debian's images and installer write: deb.debian.org, and
// security.debian.org for the security archive before Debian 12.
//
// Each is rewritten only when its repo is listed: neither expression
// matches the other's URL, so the line of one left out stays as it is.
func debianRewrites(v view) []rewrite {
	var out []rewrite
	if v.DebianHas.Security {
		out = append(out, rewrite{`https?://(deb|security)\.debian\.org/debian-security/?([[:space:]]|$)`, v.Debian.Security, 2})
	}
	if v.DebianHas.Main {
		out = append(out, rewrite{`https?://deb\.debian\.org/debian/?([[:space:]]|$)`, v.Debian.Main, 1})
	}
	return out
}

// ubuntuRewrites are Ubuntu's archive (with its country mirrors), its
// security archive, and the ports archive of every other architecture,
// which serves security too.
//
// Each is rewritten only when its repo is listed, as Debian's are.
func ubuntuRewrites(v view) []rewrite {
	var out []rewrite
	if v.UbuntuHas.Main {
		out = append(out, rewrite{`https?://([a-z]+\.)?archive\.ubuntu\.com/ubuntu/?([[:space:]]|$)`, v.Ubuntu.Main, 2})
	}
	if v.UbuntuHas.Security {
		out = append(out, rewrite{`https?://security\.ubuntu\.com/ubuntu/?([[:space:]]|$)`, v.Ubuntu.Security, 1})
	}
	if v.UbuntuHas.Ports {
		out = append(out, rewrite{`https?://ports\.ubuntu\.com/ubuntu-ports/?([[:space:]]|$)`, v.Ubuntu.Ports, 1})
	}
	return out
}

// target is a repo the sed rewrites to, and what a sources file sends it.
type target struct{ repo, carries string }

// mirrored is the distribution's repos the sed rewrites to, each that is
// listed, the archive first. Debian has no ports repo, and its listedRepos
// never says it is listed.
func (d distro) mirrored(has listedRepos) []target {
	var out []target
	if has.Main {
		out = append(out, target{d.Main, "the archive"})
	}
	if has.Security {
		out = append(out, target{d.Security, "security updates"})
	}
	if has.Ports {
		out = append(out, target{d.Ports, "the ports archive"})
	}
	return out
}

// prose names the targets as a sentence does: the repos, "a", "a and b" or
// "a, b and c"; their URLs under host as alternatives, "h/a, h/b or h/c";
// and what goes to each, "the archive to a and security updates to b".
// All three are "" for no target.
func prose(host string, ts []target) (names, urls, sends string) {
	join := func(words []string, conj string) string {
		if len(words) < 2 {
			return strings.Join(words, "")
		}
		return strings.Join(words[:len(words)-1], ", ") + " " + conj + " " + words[len(words)-1]
	}
	var ns, us, ss []string
	for _, t := range ts {
		ns = append(ns, t.repo)
		us = append(us, host+"/"+t.repo)
		ss = append(ss, t.carries+" to "+t.repo)
	}
	return join(ns, "and"), join(us, "or"), join(ss, "and")
}

// sedArgs writes the "-e" arguments of the rewrites, one per line with a
// continuation, in single quotes for a command (the mirror spelled out) or
// in double quotes for a Dockerfile (the mirror a variable, and the "$" of
// the expression escaped from the shell). Every line after the first is
// indented by indent.
func sedArgs(rs []rewrite, quote, mirror, indent string) string {
	var b strings.Builder
	for i, r := range rs {
		from := r.from
		if quote == `"` {
			from = strings.ReplaceAll(from, "$", `\$`)
		}
		if i > 0 {
			b.WriteString(" \\\n" + indent)
		}
		fmt.Fprintf(&b, "-e %ss#%s#%s/%s\\%d#%s", quote, from, mirror, r.repo, r.n, quote)
	}
	return b.String()
}

// Unlisted is a companion of a distribution's archive repo that the
// configuration does not list: Carries is what its line of a sources file
// brings, which the repo's guide leaves on the upstream.
type Unlisted struct{ Repo, Companion, Carries string }

// UnlistedCompanions is every companion missing from cfg, for each repo on
// a distribution's archive (deb.debian.org, archive.ubuntu.com), in the
// configuration's order: what serve warns about at start (apt spec §9.1),
// so that an operator who listed `debian:` alone learns that its guide
// sends security updates straight to Debian. It asks the view the guides
// are rendered from, so that the warning and the guide's note never
// disagree. A companion listed alone, or a third party's repo, has none to
// miss.
func UnlistedCompanions(cfg *config.Config) []Unlisted {
	var out []Unlisted
	for _, repo := range cfg.Repos {
		if repo.Format != config.FormatAPT {
			continue
		}
		onArchive := func(preset string) bool {
			return slices.ContainsFunc(repo.Upstreams, func(u *config.Upstream) bool { return u.Preset == preset })
		}
		debian, ubuntu := onArchive(debianPresets[0]), onArchive(ubuntuPresets[0])
		if !debian && !ubuntu {
			continue
		}
		v, err := newView(guides.Data{Repo: repo, Lookup: cfg.Repo})
		if err != nil {
			continue
		}
		if debian && !v.DebianHas.Security {
			out = append(out, Unlisted{repo.Name, v.Debian.Security, "security updates"})
		}
		if ubuntu && !v.UbuntuHas.Security {
			out = append(out, Unlisted{repo.Name, v.Ubuntu.Security, "security updates"})
		}
		if ubuntu && !v.UbuntuHas.Ports {
			out = append(out, Unlisted{repo.Name, v.Ubuntu.Ports, "arm64 and the other ports"})
		}
	}
	return out
}
