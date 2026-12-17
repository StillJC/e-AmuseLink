package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func load(t *testing.T, text string) (*Config, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(path)
}

func TestDefaultIsValid(t *testing.T) {
	c, err := load(t, Default)
	if err != nil {
		t.Fatal(err)
	}
	warnings, err := c.Validate()
	if err != nil || len(warnings) != 0 {
		t.Fatalf("%v %v", warnings, err)
	}
	if c.Server.Host != "127.0.0.1" || c.Server.Port != 8080 || c.Server.ServicesUrl != "192.168.50.1" ||
		c.Server.Keepalive != "pa=192.168.0.1&ga=133.221.3.1&ping=ping://10.2.1.10" || c.Database.DataSource != "server.db" {
		t.Fatalf("defaults changed: %+v", c.Server)
	}
}

// The configuration files shipped with eamold still load, from the repository history's own examples.
func TestEamoldConfigsLoad(t *testing.T) {
	for _, name := range []string{"config.yml", "config.arcadeduck.yml"} {
		c, err := Load(filepath.Join("..", "..", name))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if _, err := c.Validate(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

func TestLoggingIsAWarning(t *testing.T) {
	c, err := load(t, strings.Replace(Default, "logging: false", "logging: true", 1))
	if err != nil {
		t.Fatal(err)
	}
	warnings, err := c.Validate()
	if err != nil || len(warnings) != 1 {
		t.Fatalf("%v %v", warnings, err)
	}
}

func TestInvalidConfigurations(t *testing.T) {
	cases := map[string][2]string{
		"all interfaces":  {`host: "127.0.0.1"`, `host: "0.0.0.0"`},
		"LAN address":     {`host: "127.0.0.1"`, `host: "192.168.1.10"`},
		"host name":       {`host: "127.0.0.1"`, `host: "localhost"`},
		"IPv6 loopback":   {`host: "127.0.0.1"`, `host: "::1"`},
		"port zero":       {`port: 8080`, `port: 0`},
		"port too large":  {`port: 8080`, `port: 70000`},
		"services URL":    {`services_host: "192.168.50.1"`, `services_host: "http://192.168.50.1/"`},
		"no services":     {`services_host: "192.168.50.1"`, `services_host: ""`},
		"driver":          {`driver: "sqlite"`, `driver: "postgres"`},
		"memory database": {`datasource: "server.db"`, `datasource: ":memory:"`},
		"absolute path":   {`datasource: "server.db"`, `datasource: "/var/server.db"`},
		"parent path":     {`datasource: "server.db"`, `datasource: "../server.db"`},
		"sqlite URI":      {`datasource: "server.db"`, `datasource: "file:server.db?mode=rwc"`},
	}
	for name, edit := range cases {
		t.Run(name, func(t *testing.T) {
			text := strings.Replace(Default, edit[0], edit[1], 1)
			if text == Default {
				t.Fatal("edit not applied")
			}
			c, err := load(t, text)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := c.Validate(); err == nil {
				t.Fatal("accepted")
			}
		})
	}
}

func TestUnknownKeyAndEmptyFile(t *testing.T) {
	if _, err := load(t, Default+"\nservr:\n  host: x\n"); err == nil {
		t.Fatal("unknown key accepted")
	}
	if _, err := load(t, ""); err == nil {
		t.Fatal("empty file accepted")
	}
}
