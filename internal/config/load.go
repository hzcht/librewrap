package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/hzcht/librewrap/internal/keyring"
)

var envRefPattern = regexp.MustCompile(`^\$\{([A-Za-z_][A-Za-z0-9_]*)\}$`)

// Lookup resolves an environment variable name. A nil lookup uses os.LookupEnv.
type Lookup func(string) (string, bool)

// Load reads, expands environment references, validates and defaults a config file.
// Errors identify the offending key but never include secret values.
func Load(path string) (*Config, error) {
	// #nosec G304 -- path is a local CLI argument, not untrusted network input.
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config %q: %w", path, err)
	}
	return Parse(data)
}

// LoadWithLookup is Load with a custom environment lookup (used by hot reload).
func LoadWithLookup(path string, lookup Lookup) (*Config, error) {
	// #nosec G304 -- path is a local CLI argument, not untrusted network input.
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config %q: %w", path, err)
	}
	return ParseWithLookup(data, lookup)
}

// Parse is Load over raw YAML bytes; unknown fields are rejected.
func Parse(data []byte) (*Config, error) {
	return ParseWithLookup(data, nil)
}

// ParseWithLookup is Parse with a custom environment lookup.
func ParseWithLookup(data []byte, lookup Lookup) (*Config, error) {
	var cfg Config
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}
	if err := expandSecrets(&cfg, lookup); err != nil {
		return nil, err
	}
	cfg.applyDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func envLookup(lookup Lookup) Lookup {
	if lookup == nil {
		return os.LookupEnv
	}
	return lookup
}

func expandSecrets(cfg *Config, lookup Lookup) error {
	lookup = envLookup(lookup)
	if len(cfg.Providers) == 0 {
		return errors.New("providers must not be empty")
	}
	for name, p := range cfg.Providers {
		if p == nil {
			return fmt.Errorf("provider %q: empty definition", name)
		}
		if p.APIKey != "" {
			val, err := expandSecretRef(p.APIKey, lookup)
			if err != nil {
				return fmt.Errorf("provider %q: %w", name, err)
			}
			p.APIKey = val
		}
		for i, raw := range p.APIKeys {
			val, err := expandSecretRef(raw, lookup)
			if err != nil {
				return fmt.Errorf("provider %q: api_keys[%d]: %w", name, i, err)
			}
			p.APIKeys[i] = val
		}
	}
	if cfg.Server.APIKey != "" {
		val, err := expandSecretRef(cfg.Server.APIKey, lookup)
		if err != nil {
			return fmt.Errorf("server.api_key: %w", err)
		}
		cfg.Server.APIKey = val
	}
	val, err := expandOptionalEnvRef(cfg.Proxy.URL, lookup)
	if err != nil {
		return fmt.Errorf("proxy.url: %w", err)
	}
	cfg.Proxy.URL = val
	for name, p := range cfg.Providers {
		val, err := expandOptionalEnvRef(p.ProxyURL, lookup)
		if err != nil {
			return fmt.Errorf("provider %q: proxy_url: %w", name, err)
		}
		p.ProxyURL = val
	}
	return nil
}

// expandOptionalEnvRef expands a full ${ENV_VAR} reference and returns any
// other value trimmed as-is.
func expandOptionalEnvRef(ref string, lookup Lookup) (string, error) {
	ref = strings.TrimSpace(ref)
	if !strings.HasPrefix(ref, "${") {
		return ref, nil
	}
	return expandEnvRef(ref, lookup)
}

func expandSecretRef(ref string, lookup Lookup) (string, error) {
	if keyring.IsRef(ref) {
		val, err := keyring.Resolve(ref)
		if err != nil {
			return "", err
		}
		return val, nil
	}
	return expandEnvRef(ref, lookup)
}

func expandEnvRef(ref string, lookup Lookup) (string, error) {
	m := envRefPattern.FindStringSubmatch(ref)
	if m == nil {
		return "", errors.New("must be an environment reference like ${ENV_VAR} or keyring:service/account")
	}
	val, ok := lookup(m[1])
	if !ok || val == "" {
		return "", fmt.Errorf("environment variable %s is not set", m[1])
	}
	return val, nil
}
