package config

import (
	"bytes"
	"fmt"
	"io"
	"os"

	"gopkg.in/yaml.v3"
)

// Parse reads YAML configuration from r, strictly rejecting unknown fields and validating constraints.
func Parse(r io.Reader) (*Config, error) {
	dec := yaml.NewDecoder(r)
	dec.KnownFields(true)

	var cfg Config
	if err := dec.Decode(&cfg); err != nil {
		if err == io.EOF {
			return nil, fmt.Errorf("empty configuration: %w", ErrInvalidConfig)
		}
		return nil, fmt.Errorf("decode config: %w", err)
	}

	if err := Validate(&cfg); err != nil {
		return nil, err
	}

	return &cfg, nil
}

// ParseBytes parses and validates YAML configuration from a byte slice.
func ParseBytes(data []byte) (*Config, error) {
	return Parse(bytes.NewReader(data))
}

// ParseFile opens, parses, and validates the YAML configuration file at path.
func ParseFile(path string) (*Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open config file: %w", err)
	}
	defer func() { _ = f.Close() }() // why: close read-only file descriptor

	return Parse(f)
}
