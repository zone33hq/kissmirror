package config

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"os"

	"go.yaml.in/yaml/v3"
)

//go:embed defaults.yaml
var defaultsYAML []byte

// Options selects what Load reads.
type Options struct {
	Path string // the user's file; "" loads the built-in defaults alone
	Data string // when not empty, overrides `data` (the --data flag)
	// DataOptional drops the requirement that `data` be set, for a command
	// that never opens the store. `client-config` is the one: it renders the
	// guides from the configuration alone, it has no --data flag (spec
	// §11.2), and it must work on a machine that is not the server. With it
	// set and nothing naming a data directory, Config.Data stays empty;
	// everything else is validated as usual.
	DataOptional bool
	Getenv       func(string) (string, bool) // nil means os.LookupEnv
}

// Load reads the embedded defaults and the user's file, merges them, and
// returns the resolved configuration.
func Load(opts Options) (*Config, error) {
	var user []byte
	if opts.Path != "" {
		b, err := os.ReadFile(opts.Path)
		if err != nil {
			return nil, err
		}
		user = b
	}
	cfg, err := load(defaultsYAML, user, opts)
	if err != nil && opts.Path != "" {
		return nil, fmt.Errorf("%s: %w", opts.Path, err)
	}
	return cfg, err
}

func load(defaults, user []byte, opts Options) (*Config, error) {
	droot, err := parseRoot(defaults)
	if err != nil {
		return nil, fmt.Errorf("embedded defaults: %w", err)
	}
	uroot, err := parseRoot(user)
	if err != nil {
		return nil, err
	}
	if err := checkRemovedKeys(uroot); err != nil {
		return nil, err
	}
	if err := checkReposShape(uroot); err != nil {
		return nil, err
	}
	// Unknown keys are caught on the user's own text, so that the line
	// numbers of the error are the lines of the user's file.
	if err := strictCheck(user); err != nil {
		return nil, err
	}
	if mapIndex(uroot, "presets") >= 0 {
		return nil, errors.New("presets: presets cannot be defined in a configuration file")
	}
	cat := mapGet(droot, "catalogue")
	mapDelete(droot, "catalogue")
	// The user's repos: is the list of repos that exist, so it replaces the
	// demo set whole instead of merging into it (defaults first-run spec
	// §2.1). A null keeps the demo set, as a null never overrides.
	if v := mapGet(uroot, "repos"); v != nil && !isNull(v) {
		mapDelete(droot, "repos")
	}
	var raw rawConfig
	if merged := mergeNodes(droot, uroot); merged != nil {
		if raw.catalogue, err = expandCatalogue(mapGet(merged, "repos"), cat); err != nil {
			return nil, err
		}
		if err := merged.Decode(&raw); err != nil {
			return nil, err
		}
	}
	if opts.Data != "" {
		raw.Data = opts.Data
	}
	raw.userDefaultRepo = mapGet(mapGet(uroot, "oci"), "default_repo") != nil
	return resolve(&raw, opts)
}

// strictCheck decodes one document with unknown keys refused.
func strictCheck(data []byte) error {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var raw rawConfig
	if err := dec.Decode(&raw); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}
