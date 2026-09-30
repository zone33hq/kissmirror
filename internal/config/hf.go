package config

import (
	"fmt"
	"slices"
	"strings"
)

// The file classes of an hf repo (AI spec §8.2): a file is classified by its
// name, and refuse lists the classes refused.
const (
	HFClassPickle     = "pickle"      // *.bin, *.pt, *.pth, *.ckpt, *.pkl, ...: loading them can run code
	HFClassKeras      = "keras"       // *.h5, *.keras: a Lambda layer can run code
	HFClassRemoteCode = "remote_code" // *.py: what trust_remote_code and dataset loading scripts run
)

// hfClasses is every class, in the order of the spec's table.
var hfClasses = []string{HFClassPickle, HFClassKeras, HFClassRemoteCode}

// hfDefaultRefuse is refuse when an hf repo does not set it, the catalogue
// entry included (AI spec §8.2).
var hfDefaultRefuse = []string{HFClassPickle, HFClassRemoteCode}

// HFAllow is one entry of an hf repo's allow list (AI spec §8.2): the
// classes lifted for the repo ids that Repo, a glob of the deny syntax,
// matches, and why. The reason is required: it is what a review of the file
// reads.
type HFAllow struct {
	Repo    string   `yaml:"repo"`
	Classes []string `yaml:"classes"`
	Reason  string   `yaml:"reason"`
}

// checkHFKeys refuses, on a repo of another format, the keys only an hf
// repo has. It runs before a hosted repo takes its own path, so that no
// repo of any type carries a policy that nothing reads.
func checkHFKeys(where string, rr *rawRepo) error {
	if rr.Format == FormatHF {
		return nil
	}
	for _, k := range []struct {
		key string
		set bool
	}{
		{"gated", rr.Gated != nil},
		{"refuse", rr.Refuse != nil},
		{"allow", rr.Allow != nil},
	} {
		if k.set {
			return fmt.Errorf("%s.%s: only an hf repo has %s", where, k.key, k.key)
		}
	}
	return nil
}

// resolveHF checks the policy keys of an hf repo and sets them on repo.
// Refuse is never nil once resolved: absent is the default, and refuse: []
// is an empty list, the policy off (AI spec §8.2).
func resolveHF(where string, rr *rawRepo, repo *Repo) error {
	if err := checkHFIDs(where+".gated", rr.Gated); err != nil {
		return err
	}
	repo.Gated = rr.Gated
	repo.Refuse = slices.Clone(hfDefaultRefuse)
	if rr.Refuse != nil {
		if err := checkHFClasses(where+".refuse", *rr.Refuse); err != nil {
			return err
		}
		repo.Refuse = append([]string{}, *rr.Refuse...)
	}
	for i, a := range rr.Allow {
		at := fmt.Sprintf("%s.allow[%d]", where, i)
		if err := checkHFIDs(at+".repo", []string{a.Repo}); err != nil {
			return err
		}
		if len(a.Classes) == 0 {
			return fmt.Errorf("%s.classes: at least one class is required", at)
		}
		if err := checkHFClasses(at+".classes", a.Classes); err != nil {
			return err
		}
		if strings.TrimSpace(a.Reason) == "" {
			return fmt.Errorf("%s.reason: required, it says why the classes are lifted", at)
		}
	}
	repo.Allow = rr.Allow
	return nil
}

// checkHFClasses refuses an unknown class and a class listed twice.
func checkHFClasses(where string, classes []string) error {
	for i, c := range classes {
		if !slices.Contains(hfClasses, c) {
			return fmt.Errorf("%s: unknown class %q (the classes are %s)", where, c, strings.Join(hfClasses, ", "))
		}
		if slices.Contains(classes[:i], c) {
			return fmt.Errorf("%s: %q is listed twice", where, c)
		}
	}
	return nil
}

// checkHFIDs checks globs of the deny syntax that stand for Hub repo ids:
// <name> (a legacy id), <org>/<name>, and either under datasets/. A space,
// a model's "models/" prefix or a file path is refused, since no request is
// ever matched against one (survey U12). The characters are the Hub's own,
// with '*'; case is left as written, the format matching without it.
func checkHFIDs(where string, patterns []string) error {
	if err := checkGlobs(where, patterns); err != nil {
		return err
	}
	for _, p := range patterns {
		id := strings.TrimPrefix(p, "datasets/")
		segs := strings.Split(id, "/")
		ok := len(segs) <= 2 && segs[0] != "models" && segs[0] != "spaces" && segs[0] != "datasets"
		for _, s := range segs {
			ok = ok && s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_.*") == ""
		}
		if !ok {
			return fmt.Errorf("%s: %q is not a repo id: <org>/<name>, a legacy <name>, or either under datasets/, with * for any run of characters", where, p)
		}
	}
	return nil
}
