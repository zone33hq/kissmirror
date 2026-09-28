package npm

import (
	"slices"
	"strings"
)

// coreModules are the names validate-npm-package-name 7 refuses for a new
// package as core module names (lib/builtin-modules.json, node's
// builtinModules): only an unscoped name can be one.
var coreModules = []string{
	"_http_agent", "_http_client", "_http_common", "_http_incoming", "_http_outgoing", "_http_server",
	"_stream_duplex", "_stream_passthrough", "_stream_readable", "_stream_transform", "_stream_wrap",
	"_stream_writable", "_tls_common", "_tls_wrap", "assert", "assert/strict", "async_hooks", "buffer",
	"child_process", "cluster", "console", "constants", "crypto", "dgram", "diagnostics_channel", "dns",
	"dns/promises", "domain", "events", "fs", "fs/promises", "http", "http2", "https", "inspector",
	"inspector/promises", "module", "net", "os", "path", "path/posix", "path/win32", "perf_hooks",
	"process", "punycode", "querystring", "readline", "readline/promises", "repl", "stream",
	"stream/consumers", "stream/promises", "stream/web", "string_decoder", "sys", "timers",
	"timers/promises", "tls", "trace_events", "tty", "url", "util", "util/types", "v8", "vm", "wasi",
	"worker_threads", "zlib", "node:sea", "node:sqlite", "node:test", "node:test/reporters",
}

// CheckNewName is the rule for the name of a package a hosted repo is
// published to (Plan R ruling R2): validate-npm-package-name's
// validForNewPackages (version 7, the one npm 11 bundles), which the public
// registry applies, and the proxy's validName besides, which reads the
// name from a URL and a store key. Existing names are read with validName
// alone: this rule is for names that do not exist yet. It keeps every
// stored name lower case, so that no two packages differ only by case, and
// their keys cannot be one file on a case-insensitive filesystem. Its
// refusals are 400 Refusals with validate-npm-package-name's own text: the
// first of its errors, else of its warnings (the rules for new names).
func CheckNewName(name string) error {
	if msg := newNameProblem(name); msg != "" {
		return badRequest("invalid package name %.220q: %s", name, msg)
	}
	if !validName(name) {
		return badRequest("invalid package name %.220q: name is not a valid package name", name)
	}
	return nil
}

// newNameProblem is validate-npm-package-name(name)'s first error, else its
// first warning, in the order it checks them; "" when the name is valid for
// new packages.
func newNameProblem(name string) string {
	var errs, warns []string
	if name == "" {
		errs = append(errs, "name length must be greater than zero")
	}
	if strings.HasPrefix(name, ".") {
		errs = append(errs, "name cannot start with a period")
	}
	if strings.HasPrefix(name, "-") {
		errs = append(errs, "name cannot start with a hyphen")
	}
	if strings.HasPrefix(name, "_") {
		errs = append(errs, "name cannot start with an underscore")
	}
	if strings.TrimSpace(name) != name {
		errs = append(errs, "name cannot contain leading or trailing spaces")
	}
	lower := strings.ToLower(name)
	for _, excluded := range []string{"node_modules", "favicon.ico"} {
		if lower == excluded {
			errs = append(errs, excluded+" is not a valid package name")
		}
	}
	if slices.Contains(coreModules, lower) {
		warns = append(warns, name+" is a core module name")
	}
	// validate-npm-package-name counts UTF-16 code units: a name of more
	// than 214 bytes that is not ASCII is refused below, as not
	// URL-friendly, whatever its count.
	if len(name) > maxName {
		warns = append(warns, "name can no longer contain more than 214 characters")
	}
	if lower != name {
		warns = append(warns, "name can no longer contain capital letters")
	}
	last := name[strings.LastIndexByte(name, '/')+1:]
	if strings.ContainsAny(last, "~'!()*") {
		warns = append(warns, `name can no longer contain special characters ("~'!()*")`)
	}
	if !uriComponentSafe(name) {
		// Maybe a scoped name, @user/package (its scopedPackagePattern,
		// ^(?:@([^/]+?)[/])?([^/]+?)$).
		ok := false
		if user, pkg, found := strings.Cut(strings.TrimPrefix(name, "@"), "/"); strings.HasPrefix(name, "@") && found && user != "" && pkg != "" && !strings.Contains(pkg, "/") {
			if strings.HasPrefix(pkg, ".") {
				errs = append(errs, "name cannot start with a period")
			}
			ok = uriComponentSafe(user) && uriComponentSafe(pkg)
		}
		if !ok {
			errs = append(errs, "name can only contain URL-friendly characters")
		}
	}
	if len(errs) > 0 {
		return errs[0]
	}
	if len(warns) > 0 {
		return warns[0]
	}
	return ""
}

// uriComponentSafe reports whether encodeURIComponent(s) === s.
func uriComponentSafe(s string) bool {
	for i := 0; i < len(s); i++ {
		if !urlSafe(s[i]) {
			return false
		}
	}
	return true
}
