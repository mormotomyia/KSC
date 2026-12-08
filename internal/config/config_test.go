package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExampleConfigIsValid(t *testing.T) {
	c, err := Load("../../ksc.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Targets) != 2 {
		t.Fatalf("targets: %d", len(c.Targets))
	}
	outline := c.Targets[0]
	if outline.Groups == nil || !outline.Groups.StripPrefix || outline.Users.Group != "outline-users" {
		t.Errorf("outline target: %+v", outline)
	}
	var opts struct {
		UserName   string `yaml:"userName"`
		Deactivate string `yaml:"deactivate"`
		UserUpdate string `yaml:"userUpdate"`
	}
	if err := c.Targets[1].DecodeOptions(&opts); err != nil || opts.UserName != "email" {
		t.Errorf("scim options: %+v %v", opts, err)
	}
}

func TestTyposAreRejected(t *testing.T) {
	for name, yaml := range map[string]string{
		"unknown field":    validKeycloak + "targets:\n  - {name: a, type: scim, url: u, tokenEnv: T, grups: {}}\n",
		"duplicate target": validKeycloak + "targets:\n  - {name: a, type: scim, url: u, tokenEnv: T}\n  - {name: a, type: scim, url: u, tokenEnv: T}\n",
		"missing url":      validKeycloak + "targets:\n  - {name: a, type: scim, tokenEnv: T}\n",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Load(write(t, yaml)); err == nil {
				t.Fatal("want error")
			}
		})
	}
}

func TestUnknownConnectorOptionIsRejected(t *testing.T) {
	c, err := Load(write(t, validKeycloak+"targets:\n  - {name: a, type: scim, url: u, tokenEnv: T, options: {usrName: email}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	var opts struct {
		UserName string `yaml:"userName"`
	}
	err = c.Targets[0].DecodeOptions(&opts)
	if err == nil || !strings.Contains(err.Error(), "usrName") {
		t.Fatalf("want error naming usrName, got %v", err)
	}
}

const validKeycloak = "keycloak: {url: https://sso, realm: r, clientId: ksc, clientSecretEnv: S}\n"

func write(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "ksc.yaml")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}
