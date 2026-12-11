package config

import (
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/zone33hq/kissmirror/internal/store"
)

const (
	defaultNotFoundTTL  = Duration(10 * time.Minute)
	defaultMaxDownloads = 32
)

// defaultTTL is the freshness of pages (pypi), files (raw), tags (oci) or
// documents (npm) when neither the upstream entry nor its preset sets one
// (spec §5.3, OCI spec §5.2, npm spec §5.2). An oci tag gets the same 30
// seconds as a pypi page, for the same reason: a CI job pulls what the
// previous job has just pushed. An npm document gets the public registry's
// 10 minutes on every upstream: a private registry's documents are no
// fresher a thing to ask for, and the not-found default is the same 10
// minutes for every format (defaultNotFoundTTL).
var defaultTTL = map[string]TTL{
	FormatPyPI: {D: 30 * time.Second},
	FormatRaw:  {D: 24 * time.Hour},
	FormatOCI:  {D: 30 * time.Second},
	FormatNPM:  {D: 10 * time.Minute},
	// apt revalidates only its release files (InRelease) and the files
	// beside the archive; everything under InRelease is content-addressed
	// (apt spec §5.2).
	FormatAPT: {D: 5 * time.Minute},
	// apk revalidates its APKINDEX files and the files beside the
	// repositories; package files are immutable (apk spec §5.2).
	FormatAPK: {D: 5 * time.Minute},
	// rpm revalidates its repomd.xml files and the files beside the
	// repositories; index and package files are immutable (rpm spec §5.2).
	FormatRPM: {D: 5 * time.Minute},
	// maven revalidates maven-metadata.xml, plain snapshots and the files
	// beside the repository; artifacts and their checksum files are
	// immutable (maven spec §5.2). The 10 minutes of npm's documents.
	FormatMaven: {D: 10 * time.Minute},
	// hf revalidates its refs (a branch or a tag of a Hub repo); the info of
	// a commit, its tree pages and its files are immutable (AI spec §6.1,
	// §8.1).
	FormatHF: {D: 10 * time.Minute},
}

// resolve validates the decoded file and builds the Config.
func resolve(raw *rawConfig, opts Options) (*Config, error) {
	getenv := opts.Getenv
	if getenv == nil {
		getenv = os.LookupEnv
	}
	cfg := &Config{
		Listen: raw.Listen, AdminListen: raw.AdminListen, Data: raw.Data, TLS: raw.TLS,
		Dashboard: raw.Dashboard, ShutdownDrain: raw.ShutdownDrain,
		Log: raw.Log, Cleanup: raw.Cleanup,
		Egress: Egress{Proxy: raw.Egress.Proxy, NoProxy: raw.Egress.NoProxy, CAFile: raw.Egress.CAFile},
	}
	switch {
	case cfg.Data == "" && !opts.DataOptional:
		return nil, errors.New("data: required (set `data` in the configuration file, or pass --data)")
	case (cfg.TLS.Cert == "") != (cfg.TLS.Key == ""):
		return nil, errors.New("tls: cert and key must be set together")
	case !slices.Contains([]string{"debug", "info", "warn", "error"}, cfg.Log.Level):
		return nil, fmt.Errorf("log.level: %q is not one of debug, info, warn, error", cfg.Log.Level)
	case !slices.Contains([]string{"json", "text"}, cfg.Log.Format):
		return nil, fmt.Errorf("log.format: %q is not one of json, text", cfg.Log.Format)
	case !slices.Contains([]string{LogRequestsAll, LogRequestsErrors, LogRequestsNone}, cfg.Log.Requests):
		return nil, fmt.Errorf("log.requests: %q is not one of all, errors, none", cfg.Log.Requests)
	case cfg.Cleanup.UnusedDays < 0:
		return nil, errors.New("cleanup.unused_days: must not be negative")
	}
	for _, l := range []struct{ field, addr string }{{"listen", cfg.Listen}, {"admin_listen", cfg.AdminListen}} {
		if err := checkListen(l.field, l.addr); err != nil {
			return nil, err
		}
	}
	// Here and not only in server.New, which keeps it as a backstop: a
	// refusal at load is what `config check` reports, and serve stops before
	// it opens the data directory or audits a start it will not make.
	if !IsLoopback(cfg.AdminListen) {
		return nil, fmt.Errorf("admin_listen %q %s", cfg.AdminListen, AdminNotLoopback)
	}
	// Parsed at load, not per request: a malformed network must stop the
	// process, not silently widen or narrow what the log believes.
	if err := cfg.SetTrustedProxies(raw.TrustedProxies); err != nil {
		return nil, err
	}
	// With DataOptional and nothing naming a directory there is no path to
	// make absolute; Data stays empty and no caller of such a Config opens a
	// store.
	if cfg.Data != "" {
		abs, err := filepath.Abs(cfg.Data)
		if err != nil {
			return nil, fmt.Errorf("data: %w", err)
		}
		cfg.Data = abs
	}
	if err := checkEgress(cfg.Egress); err != nil {
		return nil, err
	}
	var err error
	if cfg.Egress.ProxyAuth, err = resolveProxyAuth(cfg.Egress.Proxy, raw.Egress.ProxyAuth, getenv); err != nil {
		return nil, err
	}
	if cfg.AdminUI, err = resolveAdminUI(raw.AdminUI, getenv); err != nil {
		return nil, err
	}
	if cfg.APT, err = resolveAPT(raw.APT); err != nil {
		return nil, err
	}
	if cfg.Auth, err = resolveAuthSettings(raw.Auth); err != nil {
		return nil, err
	}
	if cfg.APK, err = resolveAPK(raw.APK); err != nil {
		return nil, err
	}
	if cfg.RPM, err = resolveRPM(raw.RPM); err != nil {
		return nil, err
	}
	if cfg.Tunnel, err = resolveTunnel(raw.Tunnel); err != nil {
		return nil, err
	}

	names := make([]string, 0, len(raw.Repos))
	for name := range raw.Repos {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		rr := raw.Repos[name]
		// A name the store refuses (Docker:) may still be a built-in one
		// with a capital: the hint compares its lower-case form.
		if err := store.ValidateRepo(name); err != nil {
			return nil, fmt.Errorf("repos.%s: %w%s", name, err, catalogueHint(strings.ToLower(name), raw.catalogue))
		}
		// A built-in name has been given its entry's definition by now; any
		// other name is a repo of one's own, which says its format. Checked
		// before enabled: false, so that a mistyped name one means to switch
		// off is not accepted in silence.
		builtin := slices.Contains(raw.catalogue, name)
		// A hosted repo named like a catalogue entry is the operator's own:
		// expandCatalogue left the entry out, and the repo is not built-in
		// (hosted spec §4). A type this version does not have is refused
		// before the sentence about format and upstreams, which is not the
		// problem.
		if err := checkRepoType("repos."+name, rr); err != nil {
			return nil, err
		}
		builtin = builtin && !isHosted(rr) && !isTunnel(rr)
		if !builtin && (rr == nil || rr.Format == "") {
			return nil, fmt.Errorf("repos.%s: a new repo needs format and upstreams%s", name, catalogueHint(name, raw.catalogue))
		}
		if rr.Enabled != nil && !*rr.Enabled {
			cfg.Disabled = append(cfg.Disabled, name)
			continue
		}
		repo, err := resolveRepo(name, rr, cfg.Cleanup.UnusedDays, raw.Presets, getenv)
		if err != nil {
			return nil, err
		}
		repo.Builtin = builtin
		cfg.Repos = append(cfg.Repos, repo)
	}
	if err := checkAliases(cfg.Repos, names); err != nil {
		return nil, err
	}
	if err := checkRepoListeners(cfg); err != nil {
		return nil, err
	}
	if err := checkTunnel(cfg); err != nil {
		return nil, err
	}
	if cfg.OCI.DefaultRepo, err = resolveDefaultRepo(cfg.Repos, raw.OCI.DefaultRepo, raw.userDefaultRepo); err != nil {
		return nil, err
	}
	return cfg, nil
}

// serviceRE matches a port given as a service name, as /etc/services spells
// it.
var serviceRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]*$`)

// AdminNotLoopback is why an admin listener off loopback is refused (auth
// spec §6.6, amended by the fix wave, I4; it was a warning in step 1,
// §11.1). The admin API acts as root, with no authentication of its own:
// "loopback is the credential" holds only on loopback. It is exported
// because server.New refuses the same address with the same sentence, for a
// Config that was not loaded from a file.
const AdminNotLoopback = "is not a loopback address: the admin API acts as root over users and tokens, and over the cache, " +
	"with no authentication of its own, so anyone who reached it would be root. Bind admin_listen to loopback " +
	"(127.0.0.1:8081 or [::1]:8081) and reach it from another machine through SSH (ssh -L 8081:127.0.0.1:8081 <host>)"

// IsLoopback reports whether a listen address is reachable only from this
// host: an explicit loopback address, or a host name that resolves to
// loopback alone. An address with no host — ":8081" — is every interface,
// which is not loopback.
//
// It is exported because server.New asks the same question as a backstop,
// and two answers to "is this loopback?" would eventually disagree.
func IsLoopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil || host == "" {
		return false
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback()
	}
	// A name: it is loopback only when everything it resolves to is. A name
	// that does not resolve is not assumed to be safe.
	ips, err := net.LookupIP(host)
	if err != nil || len(ips) == 0 {
		return false
	}
	for _, ip := range ips {
		if !ip.IsLoopback() {
			return false
		}
	}
	return true
}

// checkListen accepts a "host:port" listen address. An empty host means
// every interface; the port is a number or a service name.
func checkListen(field, addr string) error {
	bad := fmt.Errorf("%s: %q is not a listen address (want host:port, such as \":8080\" or \"127.0.0.1:8081\")", field, addr)
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return bad
	}
	if n, err := strconv.Atoi(port); err == nil {
		if n < 0 || n > 65535 {
			return bad
		}
		return nil
	}
	if !serviceRE.MatchString(port) {
		return bad
	}
	return nil
}

func checkEgress(e Egress) error {
	// The proxy URL can hold a password, so the error names the field and
	// says what is wrong; it never echoes the value.
	if e.Proxy != "" {
		u, err := url.Parse(e.Proxy)
		if err != nil || u.Scheme == "" || u.Host == "" {
			return errors.New("egress.proxy: must be an absolute URL with a scheme and a host, such as http://proxy.corp:3128")
		}
		if u.User != nil {
			return errors.New("egress.proxy: must not contain credentials; put them in egress.proxy_auth")
		}
	}
	// A bundle that holds no certificate would be found only when a fetch
	// fails, so it is read and parsed here.
	if e.CAFile != "" {
		b, err := os.ReadFile(e.CAFile)
		if err != nil {
			return fmt.Errorf("egress.ca_file: %w", err)
		}
		if !x509.NewCertPool().AppendCertsFromPEM(b) {
			return fmt.Errorf("egress.ca_file: %s holds no PEM certificate", e.CAFile)
		}
	}
	return nil
}

// resolveProxyAuth reads the proxy's credentials. A proxy takes a user name
// and a password; a bearer token makes no sense there.
func resolveProxyAuth(proxy string, ra *rawAuth, getenv func(string) (string, bool)) (*Auth, error) {
	if ra == nil {
		return nil, nil
	}
	if proxy == "" {
		return nil, errors.New("egress.proxy_auth: set without egress.proxy")
	}
	if ra.TokenEnv != "" || ra.TokenFile != "" {
		return nil, errors.New("egress.proxy_auth: needs username with one of password_env or password_file")
	}
	return resolveAuth("egress.proxy_auth", ra, getenv)
}

func resolveRepo(name string, rr *rawRepo, unusedDays int, presets map[string]rawPreset, getenv func(string) (string, bool)) (*Repo, error) {
	where := "repos." + name
	if !slices.Contains([]string{FormatPyPI, FormatRaw, FormatOCI, FormatNPM, FormatAPT, FormatAPK, FormatRPM, FormatMaven, FormatHF, FormatTunnel}, rr.Format) {
		return nil, fmt.Errorf("%s: format must be %q, %q, %q, %q, %q, %q, %q, %q, %q or %q, not %q", where, FormatPyPI, FormatRaw, FormatOCI, FormatNPM, FormatAPT, FormatAPK, FormatRPM, FormatMaven, FormatHF, FormatTunnel, rr.Format)
	}
	// A tunnel repo is an allowlist and nothing else: none of what follows
	// applies to it (tunnel spec §4.3).
	if rr.Format == FormatTunnel {
		return resolveTunnelRepo(where, name, rr)
	}
	if err := checkTunnelKeys(where, rr); err != nil {
		return nil, err
	}
	if err := checkHFKeys(where, rr); err != nil {
		return nil, err
	}
	// A hosted repo (or a type this version refuses) is resolved on its own
	// path: none of what follows applies to it (hosted spec §4).
	if rr.Type != "" && rr.Type != TypeProxy {
		return resolveHosted(where, name, rr)
	}
	if err := checkProxyKeys(where, rr); err != nil {
		return nil, err
	}
	if len(rr.Upstreams) == 0 {
		return nil, fmt.Errorf("%s: at least one upstream is required", where)
	}
	if err := checkGlobs(where+".deny", rr.Deny); err != nil {
		return nil, err
	}
	// The repo's own unused_days wins over cleanup.unused_days; 0 keeps
	// its objects forever.
	if rr.UnusedDays != nil {
		if *rr.UnusedDays < 0 {
			return nil, fmt.Errorf("%s.unused_days: must not be negative", where)
		}
		unusedDays = *rr.UnusedDays
	}
	// A repo's own listener exists for Docker clients, which need /v2/ at the
	// root of a host (OCI spec §4.4); no other format has a use for one.
	if rr.Listen != "" {
		if rr.Format != FormatOCI {
			return nil, fmt.Errorf("%s.listen: only an oci repo can have a listener of its own", where)
		}
		if err := checkListen(where+".listen", rr.Listen); err != nil {
			return nil, err
		}
	}
	if err := checkRepoAliases(where+".aliases", rr.Format, rr.Aliases); err != nil {
		return nil, err
	}
	repo := &Repo{Name: name, Format: rr.Format, UnusedDays: unusedDays, Deny: rr.Deny, Aliases: rr.Aliases, Listen: rr.Listen}
	if rr.Format == FormatHF {
		if err := resolveHF(where, rr, repo); err != nil {
			return nil, err
		}
	}
	seen := map[string]bool{}
	for i := range rr.Upstreams {
		u, err := resolveUpstream(fmt.Sprintf("%s.upstreams[%d]", where, i), &rr.Upstreams[i], rr.Format, presets, getenv)
		if err != nil {
			return nil, err
		}
		if seen[u.Name] {
			return nil, fmt.Errorf("%s: duplicate upstream name %q", where, u.Name)
		}
		seen[u.Name] = true
		repo.Upstreams = append(repo.Upstreams, u)
	}
	return repo, nil
}

func resolveUpstream(where string, ru *rawUpstream, format string, presets map[string]rawPreset, getenv func(string) (string, bool)) (*Upstream, error) {
	u := &Upstream{Preset: ru.Preset, Name: ru.Name, URL: ru.URL, Names: ru.Names, FileHosts: ru.FileHosts, BlobHosts: ru.BlobHosts, TokenRealms: ru.TokenRealms}
	ttl, notFound, maxDownloads, libraryPrefix, services := ru.TTL, ru.NotFoundTTL, ru.MaxDownloads, ru.LibraryPrefix, ru.Services
	if ru.Preset != "" {
		p, ok := presets[ru.Preset]
		if !ok {
			return nil, fmt.Errorf("%s: unknown preset %q", where, ru.Preset)
		}
		if p.Format != format {
			return nil, fmt.Errorf("%s: preset %q is for format %q, the repo is %q", where, ru.Preset, p.Format, format)
		}
		if u.Name == "" {
			u.Name = ru.Preset
		}
		if u.URL == "" {
			u.URL = p.URL
		}
		u.URLOverridden = strings.TrimSuffix(u.URL, "/") != strings.TrimSuffix(p.URL, "/")
		if u.FileHosts == nil {
			u.FileHosts = p.FileHosts
		}
		if ttl == nil {
			ttl = p.TTL
		}
		if notFound == nil {
			notFound = p.NotFoundTTL
		}
		if maxDownloads == nil {
			maxDownloads = p.MaxDownloads
		}
		if libraryPrefix == nil {
			libraryPrefix = p.LibraryPrefix
		}
		if u.BlobHosts == nil {
			u.BlobHosts = p.BlobHosts
		}
		if u.TokenRealms == nil {
			u.TokenRealms = p.TokenRealms
		}
		if services == nil {
			services = p.Services
		}
	}
	if u.Name == "" {
		return nil, fmt.Errorf("%s: name is required (or use a preset)", where)
	}
	if err := store.ValidateUpstream(u.Name); err != nil {
		return nil, fmt.Errorf("%s: %w", where, err)
	}
	normalised, err := normaliseURL(u.URL)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", where, err)
	}
	u.URL = normalised

	u.TTL = defaultTTL[format]
	if ttl != nil {
		u.TTL = *ttl
	}
	if u.TTL.Forever && format != FormatRaw {
		return nil, fmt.Errorf("%s: ttl \"forever\" is only allowed for raw repos", where)
	}
	u.NotFoundTTL = defaultNotFoundTTL
	if notFound != nil {
		u.NotFoundTTL = *notFound
	}
	u.MaxDownloads = defaultMaxDownloads
	if maxDownloads != nil {
		u.MaxDownloads = *maxDownloads
	}
	if u.MaxDownloads < 1 {
		return nil, fmt.Errorf("%s: max_downloads must be at least 1", where)
	}
	// An npm document names its tarballs by absolute URL, like a pypi page,
	// and a private registry may serve them from another host (npm spec
	// §5.2); a private apt archive may send its package files from another
	// host too (apt spec §5.2), and apk.cgr.dev sends its package files
	// from Cloudflare R2 (apk spec §5.1). A company RPM repository may send
	// its package files from another host as well (rpm spec §5.2). The Gradle
	// Plugin Portal answers some artifacts with a 303 to
	// plugins-artifacts.gradle.org or to repo.maven.apache.org (maven spec
	// §4.3, §5.1). The egress fence needs the list for all.
	if len(u.FileHosts) > 0 && format != FormatPyPI && format != FormatNPM && format != FormatAPT && format != FormatAPK && format != FormatRPM && format != FormatMaven {
		return nil, fmt.Errorf("%s: file_hosts only applies to pypi, npm, apt, apk, rpm and maven repos", where)
	}
	// Only true is refused elsewhere: Show writes library_prefix and
	// blob_hosts for oci upstreams alone, services for npm upstreams alone,
	// and a false or an empty list says nothing an upstream of another
	// format could misread (OCI spec §5.2, npm spec §5.2).
	u.LibraryPrefix = libraryPrefix != nil && *libraryPrefix
	if u.LibraryPrefix && format != FormatOCI {
		return nil, fmt.Errorf("%s: library_prefix only applies to oci repos", where)
	}
	if len(u.BlobHosts) > 0 && format != FormatOCI {
		return nil, fmt.Errorf("%s: blob_hosts only applies to oci repos", where)
	}
	if len(u.TokenRealms) > 0 && format != FormatOCI {
		return nil, fmt.Errorf("%s: token_realms only applies to oci repos", where)
	}
	u.Services = services != nil && *services
	if u.Services && format != FormatNPM {
		return nil, fmt.Errorf("%s: services only applies to npm repos", where)
	}
	if err := checkGlobs(where+".names", u.Names); err != nil {
		return nil, err
	}
	if err := checkAPTNames(where, format, u.Names); err != nil {
		return nil, err
	}
	if u.Auth, err = resolveAuth(where+".auth", ru.Auth, getenv); err != nil {
		return nil, err
	}
	return u, nil
}

// normaliseURL checks an upstream URL and makes it end in "/".
func normaliseURL(s string) (string, error) {
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" ||
		u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("url %q must be an absolute http or https URL, without credentials, query or fragment", s)
	}
	if !strings.HasSuffix(u.Path, "/") {
		u.Path += "/"
	}
	return u.String(), nil
}

func checkGlobs(where string, globs []string) error {
	for _, g := range globs {
		if g == "" {
			return fmt.Errorf("%s: empty pattern", where)
		}
	}
	return nil
}

// resolveAuth checks that exactly one form of credentials is given and reads
// the secret.
func resolveAuth(where string, ra *rawAuth, getenv func(string) (string, bool)) (*Auth, error) {
	if ra == nil {
		return nil, nil
	}
	a := &Auth{
		Username: ra.Username, PasswordEnv: ra.PasswordEnv, PasswordFile: ra.PasswordFile,
		TokenEnv: ra.TokenEnv, TokenFile: ra.TokenFile,
	}
	passwords := count(a.PasswordEnv, a.PasswordFile)
	tokens := count(a.TokenEnv, a.TokenFile)
	var err error
	switch {
	case a.Username != "" && passwords == 1 && tokens == 0:
		a.password, err = readSecret(a.PasswordEnv, a.PasswordFile, getenv)
	case a.Username == "" && passwords == 0 && tokens == 1:
		a.token, err = readSecret(a.TokenEnv, a.TokenFile, getenv)
	default:
		err = errors.New("auth needs either username with one of password_env or password_file, or one of token_env or token_file")
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", where, err)
	}
	return a, nil
}

func count(values ...string) int {
	n := 0
	for _, v := range values {
		if v != "" {
			n++
		}
	}
	return n
}

// readSecret reads a secret from an environment variable or from a file.
// The error never contains the secret.
func readSecret(env, file string, getenv func(string) (string, bool)) (string, error) {
	var secret string
	if env != "" {
		v, ok := getenv(env)
		if !ok {
			return "", fmt.Errorf("environment variable %s is not set", env)
		}
		secret = v
	} else {
		b, err := os.ReadFile(file)
		if err != nil {
			return "", err
		}
		secret = strings.TrimRight(string(b), "\r\n")
	}
	if secret == "" {
		return "", fmt.Errorf("the secret from %s%s is empty", env, file)
	}
	return secret, nil
}
