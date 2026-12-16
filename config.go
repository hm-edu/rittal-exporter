package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"

	"go.yaml.in/yaml/v3"
)

// defaultConfigPaths are tried in order when no config file is given.
var defaultConfigPaths = []string{
	"/etc/rittal-exporter/config.yaml",
	"/etc/rittal-exporter/config.yml",
	"config.yaml",
	"config.yml",
}

// Target is a Rittal unit (CMC, PDU, LCP, ...) reachable via SNMP.
type Target struct {
	// Alias is an optional second name the unit can be requested by.
	Alias string `yaml:"alias"`
	// Host is the DNS name or IP address of the unit.
	Host string `yaml:"host"`
	// Type is copied verbatim into the "type" label of all series.
	Type string `yaml:"type"`
}

// Config is the content of the configuration file.
type Config struct {
	// Community is the SNMPv2c community used for all targets.
	Community string   `yaml:"community"`
	Targets   []Target `yaml:"targets"`
}

// loadConfig reads the given file, or the first existing default file if path
// is empty.
func loadConfig(path string) (*Config, error) {
	candidates := defaultConfigPaths
	if path != "" {
		candidates = []string{path}
	}
	for _, p := range candidates {
		data, err := os.ReadFile(p) //nolint:gosec // the path is chosen by the operator
		if errors.Is(err, fs.ErrNotExist) && path == "" {
			continue
		}
		if err != nil {
			return nil, err
		}
		cfg := &Config{}
		if err := yaml.Unmarshal(data, cfg); err != nil {
			return nil, fmt.Errorf("parse %s: %w", p, err)
		}
		if err := cfg.validate(); err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		return cfg, nil
	}
	return nil, fmt.Errorf("no config file found, looked for %v", candidates)
}

func (c *Config) validate() error {
	if c.Community == "" {
		return errors.New("community must be set")
	}
	for i, t := range c.Targets {
		if t.Host == "" {
			return fmt.Errorf("targets[%d]: host must be set", i)
		}
	}
	return nil
}

// find returns the first target with the given host or alias.
func (c *Config) find(name string) (Target, bool) {
	for _, t := range c.Targets {
		if t.Host == name || (t.Alias != "" && t.Alias == name) {
			return t, true
		}
	}
	return Target{}, false
}
