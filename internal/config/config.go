// Package config loads ksc.yaml. Secrets never live in the file: it names
// environment variables that hold them.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"

	"gopkg.in/yaml.v3"
)

type Config struct {
	Keycloak Keycloak `yaml:"keycloak"`
	Targets  []Target `yaml:"targets"`
}

type Keycloak struct {
	URL             string `yaml:"url"`   // e.g. https://sso.example.com
	Realm           string `yaml:"realm"` // realm to read users and groups from
	ClientID        string `yaml:"clientId"`
	ClientSecretEnv string `yaml:"clientSecretEnv"`
}

type Target struct {
	Name     string      `yaml:"name"`
	Type     string      `yaml:"type"` // connector type, e.g. scim or outline
	URL      string      `yaml:"url"`
	TokenEnv string      `yaml:"tokenEnv"`
	Users    UserScope   `yaml:"users"`
	Groups   *GroupScope `yaml:"groups"`  // nil: groups are not synced
	Options  yaml.Node   `yaml:"options"` // connector-specific, decoded by the connector
}

type UserScope struct {
	// Group limits the target to direct members of this Keycloak group
	// (by name). Empty: all users of the realm.
	Group string `yaml:"group"`
	// DeactivateMissing also deactivates target users that Keycloak does not
	// know at all (e.g. deleted in Keycloak). Off by default because the
	// target may have local accounts.
	DeactivateMissing bool `yaml:"deactivateMissing"`
	// Ignore lists user keys (as the connector matches them, usually email)
	// that KSC never touches, e.g. the API key owner or break-glass admins.
	Ignore []string `yaml:"ignore"`
}

type GroupScope struct {
	// Prefix selects Keycloak groups by name prefix. Empty: all groups.
	Prefix string `yaml:"prefix"`
	// StripPrefix removes the prefix in the target: outline-design -> design.
	StripPrefix bool `yaml:"stripPrefix"`
}

// Load reads and validates the config file.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var c Config
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := c.validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &c, nil
}

func (c *Config) validate() error {
	var errs []error
	k := c.Keycloak
	if k.URL == "" || k.Realm == "" || k.ClientID == "" || k.ClientSecretEnv == "" {
		errs = append(errs, errors.New("keycloak: url, realm, clientId and clientSecretEnv are required"))
	}
	if len(c.Targets) == 0 {
		errs = append(errs, errors.New("no targets configured"))
	}
	seen := map[string]bool{}
	for i, t := range c.Targets {
		if t.Name == "" {
			errs = append(errs, fmt.Errorf("targets[%d]: name is required", i))
		} else if seen[t.Name] {
			errs = append(errs, fmt.Errorf("targets[%d]: duplicate name %q", i, t.Name))
		}
		seen[t.Name] = true
		if t.Type == "" || t.URL == "" || t.TokenEnv == "" {
			errs = append(errs, fmt.Errorf("target %q: type, url and tokenEnv are required", t.Name))
		}
	}
	return errors.Join(errs...)
}

// DecodeOptions decodes the target's options block into v (strictly).
func (t Target) DecodeOptions(v any) error {
	if t.Options.Kind == 0 {
		return nil
	}
	// Re-encode so we can decode with KnownFields: typos in options fail loudly.
	data, err := yaml.Marshal(&t.Options)
	if err != nil {
		return err
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("target %q options: %w", t.Name, err)
	}
	return nil
}

// Env reads a required environment variable.
func Env(name string) (string, error) {
	v := os.Getenv(name)
	if v == "" {
		return "", fmt.Errorf("environment variable %s is not set", name)
	}
	return v, nil
}
