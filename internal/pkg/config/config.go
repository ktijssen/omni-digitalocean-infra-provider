// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

// Package config contains configuration types and validation for the digitalocean provider.
package config

import (
	"fmt"
	"os"

	"gopkg.in/yaml.v3"
)

// Config describes digitalocean provider configuration.
type Config struct {
	DigitalOcean DigitalOceanConfig `yaml:"digitalocean"`
}

// DigitalOceanConfig holds DigitalOcean API credentials.
type DigitalOceanConfig struct {
	Token string `yaml:"token"`
}

// Load reads configuration from the given YAML file (if non-empty) and
// applies environment-variable overrides for credentials.
//
// DIGITALOCEAN_TOKEN takes precedence over the token in the file when set.
func Load(path string) (*Config, error) {
	cfg := &Config{}

	if path != "" {
		f, err := os.Open(path)
		if err != nil {
			return nil, fmt.Errorf("failed to open config file %q: %w", path, err)
		}

		defer f.Close()

		if err := yaml.NewDecoder(f).Decode(cfg); err != nil {
			return nil, fmt.Errorf("failed to parse config file %q: %w", path, err)
		}
	}

	if v := os.Getenv("DIGITALOCEAN_TOKEN"); v != "" {
		cfg.DigitalOcean.Token = v
	}

	return cfg, nil
}

// Validate checks that all required fields are set.
func (c *Config) Validate() error {
	if c.DigitalOcean.Token == "" {
		return fmt.Errorf("digitalocean.token is required (set in config file or DIGITALOCEAN_TOKEN env var)")
	}

	return nil
}
