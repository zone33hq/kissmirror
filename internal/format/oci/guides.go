package oci

import (
	"embed"
	"errors"
	"fmt"
	"net"
	"strings"
	"text/template"

	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/guides"
)

// The guide templates are embedded, so that an instance in an air gap serves
// its own documentation (OCI spec §10). They are text templates, as pypi's
// are: what they render is a file or a command a user copies, and escaping
// belongs to the page that shows it.
//
//go:embed guides/*.tmpl
var guideFiles embed.FS

// snippetSpec declares one unit of a guide. The identifiers are the fixed
// vocabulary the client matrix runs (OCI spec §10). when, if set, says
// whether the snippet applies to the repo at all: the connector-port form
// exists only for a repo with a listener of its own.
type snippetSpec struct {
	id, title, lang string
	when            func(view) bool
}

type guideSpec struct {
	env, title string
	snippets   []snippetSpec
	// hosted marks the guides of a hosted oci repo (Plan S ruling S20): a
	// hosted environment is a guide of hosted repos only, and every other
	// one of proxy repos only, as npm's are (Plan R ruling R17). A mirror
	// guide tells a client to pull through a registry's mirror, which a
	// hosted repo is not; a hosted repo takes pushes, which a proxy repo
	// refuses.
	hosted bool
}

// specs are the six environments of OCI spec §10, in the order the index
// lists them: the engines first, then the builders, then the Dockerfile.
// Each client's snippet "with a token" for a closed repo (auth spec §11)
// comes last: a login, or the file the client reads its credentials from.
// The Dockerfile has none: its base image is pulled with the builder's.
var specs = []guideSpec{
	{env: "dockerd", title: "Docker Engine", snippets: []snippetSpec{
		{id: "daemon.json", title: "/etc/docker/daemon.json", lang: "json"},
		{id: "docker.pull", title: "Pull through this repo", lang: "bash"},
		{id: "daemon.json.port", title: "daemon.json for this repo's own port", lang: "json",
			when: func(v view) bool { return v.PortHost != "" }},
		{id: "docker.login", title: "With a token: docker login", lang: "bash"},
		{id: "docker.login.port", title: "With a token: docker login on this repo's own port", lang: "bash",
			when: func(v view) bool { return v.PortHost != "" }},
	}},
	{env: "containerd", title: "containerd and Kubernetes nodes", snippets: []snippetSpec{
		{id: "hosts.toml.hub", title: "Docker Hub through the default repo", lang: "toml"},
		{id: "hosts.toml.registry", title: "This repo's registry", lang: "toml"},
		{id: "hosts.toml.token", title: "With a token: this repo's registry", lang: "toml"},
	}},
	{env: "podman", title: "podman, buildah, skopeo", snippets: []snippetSpec{
		{id: "registries.conf", title: "registries.conf", lang: "toml"},
		{id: "podman.login", title: "With a token: podman login", lang: "bash"},
	}},
	{env: "buildkit", title: "BuildKit and buildx", snippets: []snippetSpec{
		{id: "buildkitd.toml", title: "buildkitd.toml", lang: "toml"},
		{id: "buildx.create", title: "A buildx builder that reads it", lang: "bash"},
		{id: "buildkit.login", title: "With a token: the login the builder uses", lang: "bash"},
	}},
	{env: "kaniko", title: "kaniko", snippets: []snippetSpec{
		{id: "kaniko.args", title: "Executor arguments", lang: "bash"},
		{id: "kaniko.config", title: "With a token: kaniko's config.json", lang: "bash"},
	}},
	{env: "dockerfile", title: "Dockerfile", snippets: []snippetSpec{
		{id: "dockerfile.from", title: "Dockerfile", lang: "dockerfile"},
	}},
	// The seven of a hosted repo (Plan S ruling S20), docker first, which
	// the dashboard shows a hosted repo with. Each client logs in with a
	// token first: anonymous never pushes.
	{env: "docker-push", title: "Docker: push and pull", hosted: true, snippets: []snippetSpec{
		{id: "daemon.json.push", title: "/etc/docker/daemon.json: plain HTTP to this repo", lang: "json",
			when: func(v view) bool { return v.Insecure }},
		{id: "docker.login.push", title: "docker login with a token", lang: "bash"},
		{id: "docker.push", title: "Push an image", lang: "bash"},
		{id: "docker.pull.hosted", title: "Pull it back", lang: "bash"},
	}},
	{env: "buildx-push", title: "BuildKit and buildx: multi-platform push and the registry cache", hosted: true, snippets: []snippetSpec{
		{id: "buildx.push", title: "Build and push both platforms", lang: "bash"},
		{id: "buildx.cache", title: "The registry cache: --cache-to and --cache-from", lang: "bash"},
	}},
	{env: "crane", title: "crane", hosted: true, snippets: []snippetSpec{
		{id: "crane.login", title: "crane auth login with a token", lang: "bash"},
		{id: "crane.copy", title: "Copy an image into this repo, every platform", lang: "bash"},
		{id: "crane.ls", title: "List an image's tags, and the images", lang: "bash"},
		{id: "crane.tag", title: "Add a tag (write)", lang: "bash"},
		{id: "crane.delete", title: "Remove a tag (delete)", lang: "bash"},
	}},
	{env: "oras", title: "ORAS: artifacts, attached files, discovery", hosted: true, snippets: []snippetSpec{
		{id: "oras.login", title: "oras login with a token", lang: "bash"},
		{id: "oras.push", title: "Push a file as an artifact", lang: "bash"},
		{id: "oras.attach", title: "Attach an SBOM to it", lang: "bash"},
		{id: "oras.discover", title: "List what is attached", lang: "bash"},
		{id: "oras.pull", title: "Pull the artifact", lang: "bash"},
	}},
	{env: "helm", title: "Helm charts", hosted: true, snippets: []snippetSpec{
		{id: "helm.login", title: "helm registry login with a token", lang: "bash"},
		{id: "helm.push", title: "Push a chart", lang: "bash"},
		{id: "helm.pull", title: "Pull or install it", lang: "bash"},
	}},
	{env: "cosign", title: "cosign: sign and verify", hosted: true, snippets: []snippetSpec{
		{id: "cosign.login", title: "cosign login with a token", lang: "bash"},
		{id: "cosign.sign", title: "Sign an image by digest", lang: "bash"},
		{id: "cosign.verify", title: "Verify it", lang: "bash"},
		{id: "cosign.sign.legacy", title: "The legacy signature tag, for older verifiers", lang: "bash"},
	}},
	{env: "podman-push", title: "podman, buildah, skopeo: push", hosted: true, snippets: []snippetSpec{
		{id: "podman.login.push", title: "podman login with a token", lang: "bash"},
		{id: "podman.push", title: "Push an image", lang: "bash"},
		{id: "skopeo.login.push", title: "skopeo login with a token, where podman is not installed", lang: "bash"},
		{id: "skopeo.copy.push", title: "Copy an image into this repo with skopeo", lang: "bash"},
	}},
}

// Guides returns the oci guide templates, one per environment.
func Guides() []guides.Template {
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

// commonFile holds the blocks every environment's template may use: what is
// true of an image reference whichever client writes it.
const commonFile = "guides/common.tmpl"

// hostedFile holds the blocks the guides of a hosted repo share: what it
// is, and the pitfalls of pushing to it (Plan S ruling S20).
const hostedFile = "guides/hosted.tmpl"

// newGuideTemplate parses an environment's template file, with the common
// blocks. A template that does not parse is a programming error caught by
// the package's tests.
func newGuideTemplate(s guideSpec) *guideTemplate {
	t := template.New(s.env)
	files := []string{commonFile, "guides/" + s.env + ".tmpl"}
	if s.hosted {
		files = append(files, hostedFile)
	}
	for _, name := range files {
		body, err := guideFiles.ReadFile(name)
		if err != nil {
			panic(fmt.Sprintf("oci: guide %s: %v", s.env, err))
		}
		if t, err = t.Parse(string(body)); err != nil {
			panic(fmt.Sprintf("oci: guide %s: %v", s.env, err))
		}
	}
	return &guideTemplate{spec: s, tmpl: t}
}

func (g *guideTemplate) Env() string   { return g.spec.env }
func (g *guideTemplate) Title() string { return g.spec.title }

// ForRepo scopes the guide (guides.RepoScoped): a hosted environment is a
// hosted repo's, every other one a proxy repo's (Plan S ruling S20).
func (g *guideTemplate) ForRepo(r *config.Repo) bool { return r.Hosted() == g.spec.hosted }

// Render produces the guide for one instance and one repo.
func (g *guideTemplate) Render(d guides.Data) (guides.Guide, error) {
	v, err := newView(d)
	if err != nil {
		return guides.Guide{}, err
	}
	out := guides.Guide{Format: config.FormatOCI, Env: g.spec.env, Title: g.spec.title}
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
		if s.when != nil && !s.when(v) {
			continue
		}
		body, err := g.block("snippet:"+s.id, v)
		if err != nil {
			return guides.Guide{}, err
		}
		if body == "" {
			return guides.Guide{}, fmt.Errorf("oci: guide %s: snippet %s is empty", g.spec.env, s.id)
		}
		out.Snippets = append(out.Snippets, guides.Snippet{ID: s.id, Title: s.title, Lang: s.lang, Body: body})
	}
	return out, nil
}

// block executes one named block of the environment's template.
func (g *guideTemplate) block(name string, v view) (string, error) {
	t := g.tmpl.Lookup(name)
	if t == nil {
		return "", fmt.Errorf("oci: guide %s: no block %q", g.spec.env, name)
	}
	var b strings.Builder
	if err := t.Execute(&b, v); err != nil {
		return "", fmt.Errorf("oci: guide %s: %s: %w", g.spec.env, name, err)
	}
	return strings.Trim(b.String(), "\n"), nil
}

// view is what a guide template sees: every string a user copies, built
// here so that no template assembles a reference or a URL itself.
type view struct {
	Host     string // scheme://host[:port], the main listener
	HostPort string // host[:port]: how an image reference names this instance
	Repo     string
	Insecure bool // plain http

	// DefaultRepo is the configuration's default oci repo, "" for none, and
	// Default says whether the guide's repo is that one. The default repo
	// owns the bare /v2/<name> and is exempt from rule 1 (OCI spec §4.1):
	// a path that starts with its name is an image of that namespace, as
	// docker/dockerfile is on Docker Hub. So a client reaches it by the
	// host alone, and every other repo by the host and the repo's name.
	DefaultRepo string
	Default     bool
	// Ref is what an image reference through this repo starts with, as
	// podman, BuildKit, kaniko and docker pull write it: host[:port] for
	// the default repo, host[:port]/<repo> for any other. RepoURL is the
	// same as a URL, as containerd's host table writes it: the main
	// listener's URL, or that URL and /v2/<repo>.
	Ref, RepoURL string

	// Registry is the registry the repo mirrors, as image references and
	// client configurations name it (docker.io, ghcr.io, nexus.corp:8083);
	// Server is its URL, where a client that falls back goes.
	Registry, Server string
	// DockerHub is set when the registry is Docker Hub, whose official
	// images are library/<name> and whose pulls are rate-limited.
	DockerHub bool
	// KanikoRegistry is the registry as kaniko's --registry-map names it:
	// index.docker.io for Docker Hub, the registry itself otherwise.
	KanikoRegistry string
	// Image is an image of the registry, without the registry, for the
	// snippets that pull one; empty for a registry of the user's own, whose
	// images this instance cannot guess.
	Image string

	// PortHost is host:port of the repo's own listener (OCI spec §4.4) and
	// PortURL its URL; both empty when the repo has none.
	PortHost, PortURL string

	// Token is the secret, or the <TOKEN> placeholder (auth spec §11).
	Token string

	// The guides of a hosted repo (Plan S ruling S20). Push is what its
	// image references start with, host:port/<repo> on the main listener
	// (host:port for the default repo), or the host and port of its own
	// listener when it has one: every client pushes and pulls there,
	// since the main listener's /v2/ asks for no credentials while
	// anonymous reads an oci repo on it, and podman, skopeo and buildah
	// then never send theirs (Plan S ruling S48). PushHost is the
	// host:port a login names, and API the URL the registry API of an
	// image starts with, <API>/<image>/tags/list.
	Push, PushHost, API string
	// Immutable is the repo's immutable_tags pattern, "" for none;
	// ImmutableAll says that it is `true`, every tag.
	Immutable    string
	ImmutableAll bool
	// ReadOnly and MaxUpload are the repo's settings, which the pitfalls
	// name; MaxUpload bounds each layer.
	ReadOnly  bool
	MaxUpload string
}

// examples are images the presets' registries serve, for the snippets that
// pull one. Each is public and small.
var examples = map[string]string{
	"docker.io":         "alpine:3.20",
	"ghcr.io":           "oras-project/oras:v1.2.0",
	"quay.io":           "prometheus/busybox:latest",
	"gcr.io":            "distroless/static-debian12:latest",
	"mcr.microsoft.com": "dotnet/runtime-deps:8.0",
	"registry.k8s.io":   "pause:3.10",
	"public.ecr.aws":    "docker/library/alpine:3.20",
	"nvcr.io":           "nvidia/distroless/go:v4.1.4",
}

func newView(d guides.Data) (view, error) {
	if d.Repo == nil {
		return view{}, errors.New("oci: the guide has no repo")
	}
	if d.Repo.Hosted() {
		return newHostedView(d), nil
	}
	if len(d.Repo.Upstreams) == 0 {
		return view{}, errors.New("oci: the guide's repo has no upstream")
	}
	host := strings.TrimSuffix(d.Host, "/")
	scheme, hostPort, ok := strings.Cut(host, "://")
	if !ok {
		scheme, hostPort = "http", host
		if !d.Insecure {
			scheme = "https"
		}
	}
	up := mirrored(d.Repo)
	registry, server := registryOf(up)
	v := view{
		Host: host, HostPort: hostPort, Repo: d.Repo.Name, Insecure: d.Insecure,
		DefaultRepo: d.DefaultRepo, Default: d.DefaultRepo != "" && d.DefaultRepo == d.Repo.Name,
		Ref: hostPort + "/" + d.Repo.Name, RepoURL: host + "/v2/" + d.Repo.Name,
		Registry: registry, Server: server, DockerHub: registry == "docker.io",
		KanikoRegistry: registry, Image: examples[registry], Token: d.Secret(),
	}
	if v.Default {
		v.Ref, v.RepoURL = hostPort, host
	}
	if v.DockerHub {
		v.KanikoRegistry = "index.docker.io"
	}
	if d.Repo.Listen != "" {
		v.PortHost = net.JoinHostPort(hostname(hostPort), listenPort(d.Repo.Listen))
		v.PortURL = scheme + "://" + v.PortHost
	}
	return v, nil
}

// newHostedView is the view of a hosted repo, which mirrors no registry:
// where its images are pushed, and its settings.
func newHostedView(d guides.Data) view {
	host := strings.TrimSuffix(d.Host, "/")
	scheme, hostPort, ok := strings.Cut(host, "://")
	if !ok {
		scheme, hostPort = "http", host
		if !d.Insecure {
			scheme = "https"
		}
	}
	v := view{
		Host: host, HostPort: hostPort, Repo: d.Repo.Name, Insecure: d.Insecure,
		DefaultRepo: d.DefaultRepo, Default: d.DefaultRepo != "" && d.DefaultRepo == d.Repo.Name,
		Ref: hostPort + "/" + d.Repo.Name, RepoURL: host + "/v2/" + d.Repo.Name, Token: d.Secret(),
		ReadOnly: d.Repo.ReadOnly,
	}
	if v.Default {
		v.Ref, v.RepoURL = hostPort, host
	}
	v.Push, v.PushHost, v.API = v.Ref, hostPort, v.RepoURL
	if d.Repo.Listen != "" {
		v.PortHost = net.JoinHostPort(hostname(hostPort), listenPort(d.Repo.Listen))
		v.PortURL = scheme + "://" + v.PortHost
		v.Push, v.PushHost, v.API = v.PortHost, v.PortHost, v.PortURL+"/v2"
	} else if !v.Default {
		v.API = host + "/v2/" + d.Repo.Name
	} else {
		v.API = host + "/v2"
	}
	if p := d.Repo.ImmutableTags; p != nil {
		v.Immutable = p.Source
		v.ImmutableAll = p.Source == ".*"
	}
	if d.Repo.MaxUpload > 0 {
		v.MaxUpload = d.Repo.MaxUpload.String()
	}
	return v
}

// mirrored is the upstream whose registry the guide is about: the first one
// that is not pinned to some names, which is where a name nobody pins goes;
// the first one when every upstream is pinned.
func mirrored(repo *config.Repo) *config.Upstream {
	for _, up := range repo.Upstreams {
		if len(up.Names) == 0 {
			return up
		}
	}
	return repo.Upstreams[0]
}

// registryOf names an upstream's registry the way image references do. A
// preset is named after its registry (OCI spec §5.1), docker.io included,
// although Docker Hub's API lives at registry-1.docker.io; an upstream of
// the user's own is named by its URL's host.
func registryOf(up *config.Upstream) (registry, server string) {
	server = strings.TrimSuffix(up.URL, "/")
	if up.Preset != "" {
		return up.Preset, server
	}
	registry = server
	if _, rest, ok := strings.Cut(server, "://"); ok {
		registry = rest
	}
	if i := strings.IndexByte(registry, '/'); i >= 0 {
		registry = registry[:i]
	}
	return registry, server
}

// hostname is host[:port] without the port.
func hostname(hostPort string) string {
	if h, _, err := net.SplitHostPort(hostPort); err == nil {
		return h
	}
	return hostPort
}

// listenPort is the port of a listen address, as a number when it was given
// as a service name, since a client configuration needs the number.
func listenPort(listen string) string {
	_, port, err := net.SplitHostPort(listen)
	if err != nil {
		return listen
	}
	if n, err := net.LookupPort("tcp", port); err == nil {
		return fmt.Sprint(n)
	}
	return port
}
