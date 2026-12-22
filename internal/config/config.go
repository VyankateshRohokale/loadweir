// Package config loads and validates the load balancer's YAML config file.
package config

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/VyankateshRohokale/loadweir/internal/balancer"
)

// maxWeight only exists to catch typing mistakes.
const maxWeight = 1000

// Config is the whole config file.
type Config struct {
	Listen          string        `yaml:"listen"`
	Algorithm       string        `yaml:"algorithm"`
	LogLevel        slog.Level    `yaml:"log_level"`
	ShutdownTimeout time.Duration `yaml:"shutdown_timeout"`
	Proxy           Proxy         `yaml:"proxy"`
	Backends        []Backend     `yaml:"backends"`
}

// Proxy holds the timeouts used when talking to backends.
type Proxy struct {
	DialTimeout           time.Duration `yaml:"dial_timeout"`
	ResponseHeaderTimeout time.Duration `yaml:"response_header_timeout"`
}

// Backend is one server that receives traffic.
type Backend struct {
	ID  string `yaml:"id"`
	URL string `yaml:"url"`
	// Weight is a pointer so that "not set" (nil, meaning 1) can be told apart
	// from an explicit 0, which is a mistake worth reporting.
	Weight *int `yaml:"weight"`
}

// Default returns the values used for anything the file leaves out.
func Default() Config {
	return Config{
		Listen:          "127.0.0.1:8080",
		Algorithm:       balancer.NameRoundRobin,
		LogLevel:        slog.LevelInfo,
		ShutdownTimeout: 10 * time.Second,
		Proxy: Proxy{
			DialTimeout:           2 * time.Second,
			ResponseHeaderTimeout: 10 * time.Second,
		},
	}
}

// Load reads and validates the config file at path.
func Load(path string) (Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return Config{}, fmt.Errorf("open config: %w", err)
	}
	defer func() { _ = f.Close() }() // read-only, so a close error loses nothing

	return Parse(f)
}

// Parse reads and validates config from r. Unknown keys are an error, so a
// typo cannot silently leave a default in place.
func Parse(r io.Reader) (Config, error) {
	cfg := Default()
	dec := yaml.NewDecoder(r)
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil {
		return Config{}, fmt.Errorf("parse config: %w", err)
	}
	for i := range cfg.Backends {
		if cfg.Backends[i].Weight == nil {
			cfg.Backends[i].Weight = new(1)
		}
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, fmt.Errorf("invalid config: %w", err)
	}
	return cfg, nil
}

// Validate reports every problem at once rather than stopping at the first.
func (c Config) Validate() error {
	var errs []error
	if c.Listen == "" {
		errs = append(errs, errors.New("listen must not be empty"))
	}
	if _, err := balancer.New(c.Algorithm); err != nil {
		errs = append(errs, err)
	}
	for name, d := range map[string]time.Duration{
		"shutdown_timeout":              c.ShutdownTimeout,
		"proxy.dial_timeout":            c.Proxy.DialTimeout,
		"proxy.response_header_timeout": c.Proxy.ResponseHeaderTimeout,
	} {
		if d <= 0 {
			errs = append(errs, fmt.Errorf("%s must be greater than zero", name))
		}
	}
	if len(c.Backends) == 0 {
		errs = append(errs, errors.New("at least one backend is required"))
	}

	seen := make(map[string]bool)
	for i, b := range c.Backends {
		if b.ID == "" {
			errs = append(errs, fmt.Errorf("backends[%d]: id must not be empty", i))
		} else if seen[b.ID] {
			errs = append(errs, fmt.Errorf("backends[%d]: duplicate id %q", i, b.ID))
		}
		seen[b.ID] = true

		if b.Weight != nil && (*b.Weight < 1 || *b.Weight > maxWeight) {
			errs = append(errs, fmt.Errorf("backends[%d]: weight must be between 1 and %d", i, maxWeight))
		}
		if err := validateURL(b.URL); err != nil {
			errs = append(errs, fmt.Errorf("backends[%d]: %w", i, err))
		}
	}
	return errors.Join(errs...)
}

// validateURL accepts only scheme://host[:port]. The error never repeats the
// URL, because a rejected one may contain a password.
func validateURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return errors.New("url is not valid")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return errors.New("url must start with http:// or https://")
	}
	if u.Hostname() == "" {
		return errors.New("url must include a host")
	}
	if u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("url must be only scheme://host:port")
	}
	return nil
}
