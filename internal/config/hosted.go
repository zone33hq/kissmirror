package config

import (
	"fmt"
	"regexp"
	"slices"

	"go.yaml.in/yaml/v3"
)

// The types of a repo (hosted spec §4). A proxy repo caches its upstreams; a
// hosted repo holds what its users publish, and nothing else holds a copy.
// "group" is reserved for the step that follows and refused until then.
const (
	TypeProxy  = "proxy"
	TypeHosted = "hosted"
	typeGroup  = "group"
)

// hostedFormats are the formats a hosted repo can have (hosted spec §3):
// apt, RPM and apk need signing keys, and Maven is a later step.
var hostedFormats = []string{FormatRaw, FormatPyPI, FormatNPM, FormatOCI}

// laterHosted are the hosted formats whose plan has not landed yet: config
// refuses them, so that a file never declares a repo the server cannot
// serve. Each later plan removes its format from this list: Plan Q took
// pypi off it (Plan Q ruling Q15), Plan R npm (Plan R ruling R19), Plan S
// oci.
var laterHosted = []string{}

// defaultMaxUpload is max_upload when a hosted repo does not set it, per file
// or per blob (hosted spec §4).
var defaultMaxUpload = map[string]Size{
	FormatRaw:  10 << 30,
	FormatPyPI: 1 << 30,
	FormatNPM:  256 << 20,
	FormatOCI:  10 << 30,
}

// defaultRetentionMaxFraction is the safety valve's share of a repo's units
// when retention_max_fraction is not set (hosted spec §9.4).
const defaultRetentionMaxFraction = 0.5

// Hosted reports whether the repo is a hosted one (hosted spec §4).
func (r *Repo) Hosted() bool { return r.Type == TypeHosted }

// Pattern is an RE2 anchored on the whole string (hosted spec §4), with the
// source it was compiled from, which is what Show writes back.
type Pattern struct {
	Source string
	RE     *regexp.Regexp
}

// MatchString reports whether the whole of s matches.
func (p *Pattern) MatchString(s string) bool { return p.RE.MatchString(s) }

// MarshalYAML writes the source, so that a reload of Show's output compiles
// the same pattern.
func (p Pattern) MarshalYAML() (any, error) { return p.Source, nil }

// compilePattern anchors src on the whole string: `v\d+` matches "v12" and
// not "xv12" or "v12-rc".
func compilePattern(where, src string) (*Pattern, error) {
	if src == "" {
		return nil, fmt.Errorf("%s: empty pattern", where)
	}
	re, err := regexp.Compile(`^(?:` + src + `)$`)
	if err != nil {
		return nil, fmt.Errorf("%s: %q is not an RE2 pattern: %v", where, src, err)
	}
	return &Pattern{Source: src, RE: re}, nil
}

// everyTag is what `immutable_tags: true` stands for.
const everyTag = ".*"

// RetentionRule is one rule of a hosted repo's retention (hosted spec §9.1).
// The first rule that matches a unit decides; a unit within its rule is kept
// when younger than KeepDays, among the KeepLast most recent of its group,
// or used within KeepIfUsedDays. Zero means "not set" for every field.
type RetentionRule struct {
	// Match is nil for a rule that matches every unit.
	Match          *Pattern `yaml:"match,omitempty"`
	KeepDays       int      `yaml:"keep_days,omitempty"`
	KeepLast       int      `yaml:"keep_last,omitempty"`
	KeepIfUsedDays int      `yaml:"keep_if_used_days,omitempty"`
	// UntaggedDays (oci only) makes a rule that matches untagged manifests
	// only, and deletes them that many days after they lost their last tag.
	UntaggedDays int `yaml:"untagged_days,omitempty"`
}

// rawRetentionRule is a rule as the file writes it. Pointers mean "not set",
// so that an explicit zero can be told from an absent key.
type rawRetentionRule struct {
	Match          *string `yaml:"match"`
	KeepDays       *int    `yaml:"keep_days"`
	KeepLast       *int    `yaml:"keep_last"`
	KeepIfUsedDays *int    `yaml:"keep_if_used_days"`
	UntaggedDays   *int    `yaml:"untagged_days"`
}

// checkRepoType refuses a type this version does not know, and "group",
// which is reserved for the next step. It runs before the catalogue and
// format checks, so that `type: group` is told what it is rather than that a
// new repo needs upstreams.
func checkRepoType(where string, rr *rawRepo) error {
	if rr == nil {
		return nil
	}
	switch rr.Type {
	case "", TypeProxy:
		return nil
	case TypeHosted:
		if rr.Format == "" {
			return fmt.Errorf("%s: a hosted repo needs format (raw, pypi, npm or oci)", where)
		}
		return nil
	case typeGroup:
		return fmt.Errorf("%s.type: group repos are a later step", where)
	}
	return fmt.Errorf("%s.type: must be %q or %q, not %q", where, TypeProxy, TypeHosted, rr.Type)
}

// rawNode keeps a value as its YAML node, for a key that takes more than one
// type: immutable_tags is a pattern or a boolean.
type rawNode struct{ node yaml.Node }

func (r *rawNode) UnmarshalYAML(n *yaml.Node) error {
	r.node = *n
	return nil
}

// isHosted reports whether a decoded repo declares itself hosted.
func isHosted(rr *rawRepo) bool { return rr != nil && rr.Type == TypeHosted }

// isTunnel reports whether a decoded repo declares itself a tunnel repo. Like
// a hosted one, it is the operator's own whatever its name: a tunnel repo
// named pypi is not the built-in pypi repo (tunnel spec §4.3).
func isTunnel(rr *rawRepo) bool { return rr != nil && rr.Format == FormatTunnel }

// checkProxyKeys refuses, on a proxy repo, the keys only a hosted repo has.
// A key that does nothing is a trap: a read_only proxy repo would still
// cache, and retention on one would never run. Each refusal names its key.
func checkProxyKeys(where string, rr *rawRepo) error {
	for _, k := range []struct {
		key string
		set bool
	}{
		{"read_only", rr.ReadOnly != nil},
		{"max_upload", rr.MaxUpload != nil},
		{"overwrite", rr.Overwrite != nil},
		{"immutable_tags", rr.ImmutableTags != nil},
		{"retention", rr.Retention != nil},
		{"retention_max_fraction", rr.RetentionMaxFraction != nil},
	} {
		if k.set {
			return fmt.Errorf("%s.%s: only a hosted repo (type: hosted) has %s", where, k.key, k.key)
		}
	}
	return nil
}

// resolveHosted builds a hosted repo (hosted spec §4, Plan P ruling R2). The
// format has already been checked against the list of every format.
func resolveHosted(where, name string, rr *rawRepo) (*Repo, error) {
	if err := checkRepoType(where, rr); err != nil {
		return nil, err
	}
	if !slices.Contains(hostedFormats, rr.Format) {
		return nil, fmt.Errorf("%s.type: hosted repos are raw, pypi, npm or oci", where)
	}
	if slices.Contains(laterHosted, rr.Format) {
		return nil, fmt.Errorf("%s.type: hosted %s repos arrive with a later version", where, rr.Format)
	}
	return resolveHostedFields(where, name, rr)
}

// resolveHostedFields checks and defaults the fields of a hosted repo of any
// hosted format. It is split from resolveHosted so that the rules of the
// formats that are still refused there are tested now, and so that each
// later plan only has to remove its format from laterHosted.
func resolveHostedFields(where, name string, rr *rawRepo) (*Repo, error) {
	// A hosted repo keeps its objects until a delete or retention removes
	// them (hosted spec §2): it has no upstreams to cache from, no unused
	// days after which cleanup evicts, and no deny list, which filters what
	// comes from an upstream.
	switch {
	case rr.Upstreams != nil:
		return nil, fmt.Errorf("%s.upstreams: a hosted repo has no upstreams: it holds what is published to it", where)
	case rr.UnusedDays != nil:
		return nil, fmt.Errorf("%s.unused_days: a hosted repo is never cleaned up by age; use retention", where)
	case rr.Deny != nil:
		return nil, fmt.Errorf("%s.deny: a hosted repo has no deny list: its token scopes and grants decide who publishes", where)
	}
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
	repo := &Repo{
		Name: name, Type: TypeHosted, Format: rr.Format, Aliases: rr.Aliases, Listen: rr.Listen,
		MaxUpload: defaultMaxUpload[rr.Format], RetentionMaxFraction: defaultRetentionMaxFraction,
	}
	if rr.ReadOnly != nil {
		repo.ReadOnly = *rr.ReadOnly
	}
	if rr.MaxUpload != nil {
		if *rr.MaxUpload <= 0 {
			return nil, fmt.Errorf("%s.max_upload: must be more than zero", where)
		}
		repo.MaxUpload = *rr.MaxUpload
	}
	// Only true is refused on another format, as library_prefix is: Show
	// never writes a false, and a false says nothing another format could
	// misread.
	if rr.Overwrite != nil && *rr.Overwrite {
		if rr.Format != FormatRaw {
			return nil, fmt.Errorf("%s.overwrite: only a raw repo can allow overwriting", where)
		}
		repo.Overwrite = true
	}
	if rr.ImmutableTags != nil && !isNull(&rr.ImmutableTags.node) {
		if rr.Format != FormatOCI {
			return nil, fmt.Errorf("%s.immutable_tags: only an oci repo has tags", where)
		}
		p, err := immutableTags(where+".immutable_tags", &rr.ImmutableTags.node)
		if err != nil {
			return nil, err
		}
		repo.ImmutableTags = p
	}
	if rr.RetentionMaxFraction != nil {
		f := *rr.RetentionMaxFraction
		// NaN fails both comparisons, so it is refused too.
		if !(f > 0 && f <= 1) {
			return nil, fmt.Errorf("%s.retention_max_fraction: must be more than 0 and at most 1", where)
		}
		repo.RetentionMaxFraction = f
	}
	for i := range rr.Retention {
		rule, err := resolveRetentionRule(fmt.Sprintf("%s.retention[%d]", where, i), rr.Format, &rr.Retention[i])
		if err != nil {
			return nil, err
		}
		repo.Retention = append(repo.Retention, rule)
	}
	return repo, nil
}

// immutableTags reads `immutable_tags`: a pattern, true for every tag, or
// false for none (hosted spec §4).
func immutableTags(where string, n *yaml.Node) (*Pattern, error) {
	if n.Kind == yaml.ScalarNode && n.Tag == "!!bool" {
		var every bool
		if err := n.Decode(&every); err != nil {
			return nil, fmt.Errorf("%s: %w", where, err)
		}
		if !every {
			return nil, nil
		}
		return compilePattern(where, everyTag)
	}
	if n.Kind != yaml.ScalarNode || n.Tag != "!!str" {
		return nil, fmt.Errorf("%s: a pattern, or true for every tag", where)
	}
	return compilePattern(where, n.Value)
}

// resolveRetentionRule checks one rule (hosted spec §9.1). Every count is
// non-negative, untagged_days is for oci, and a rule must keep something:
// a rule with nothing to keep would delete every unit it matches at the
// next pass, which is never what a typo meant. An untagged_days rule is the
// one exception, and it stands alone: it matches untagged manifests, which
// have no tag for match, keep_last or keep_days to apply to.
func resolveRetentionRule(where, format string, rr *rawRetentionRule) (RetentionRule, error) {
	var rule RetentionRule
	for _, n := range []struct {
		key string
		v   *int
		out *int
	}{
		{"keep_days", rr.KeepDays, &rule.KeepDays},
		{"keep_last", rr.KeepLast, &rule.KeepLast},
		{"keep_if_used_days", rr.KeepIfUsedDays, &rule.KeepIfUsedDays},
		{"untagged_days", rr.UntaggedDays, &rule.UntaggedDays},
	} {
		if n.v == nil {
			continue
		}
		if *n.v < 0 {
			return rule, fmt.Errorf("%s.%s: must not be negative", where, n.key)
		}
		*n.out = *n.v
	}
	if rr.Match != nil {
		p, err := compilePattern(where+".match", *rr.Match)
		if err != nil {
			return rule, err
		}
		rule.Match = p
	}
	if rr.UntaggedDays != nil {
		switch {
		case format != FormatOCI:
			return rule, fmt.Errorf("%s.untagged_days: only an oci repo has untagged manifests", where)
		case rule.UntaggedDays == 0:
			return rule, fmt.Errorf("%s.untagged_days: must be at least 1 (a manifest pushed a moment ago has no tag yet)", where)
		case rr.Match != nil || rr.KeepDays != nil || rr.KeepLast != nil || rr.KeepIfUsedDays != nil:
			return rule, fmt.Errorf("%s: an untagged_days rule stands alone: match, keep_days, keep_last and keep_if_used_days apply to tags", where)
		}
		return rule, nil
	}
	if rule.KeepDays == 0 && rule.KeepLast == 0 && rule.KeepIfUsedDays == 0 {
		return rule, fmt.Errorf("%s: the rule keeps nothing: give it keep_days, keep_last or keep_if_used_days (a unit no rule matches is kept)", where)
	}
	return rule, nil
}
