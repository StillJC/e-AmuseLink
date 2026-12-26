package config

import (
	"bytes"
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
		"all interfaces":     {`host: "127.0.0.1"`, `host: "0.0.0.0"`},
		"public address":     {`host: "127.0.0.1"`, `host: "203.0.113.5"`},
		"link-local address": {`host: "127.0.0.1"`, `host: "169.254.1.1"`},
		"shared address":     {`host: "127.0.0.1"`, `host: "100.64.0.1"`},
		"next to private":    {`host: "127.0.0.1"`, `host: "172.32.0.1"`},
		"private IPv6":       {`host: "127.0.0.1"`, `host: "fd00::1"`},
		"mapped private":     {`host: "127.0.0.1"`, `host: "::ffff:192.168.1.10"`},
		"host name":          {`host: "127.0.0.1"`, `host: "localhost"`},
		"IPv6 loopback":      {`host: "127.0.0.1"`, `host: "::1"`},
		"mapped IPv4":        {`host: "127.0.0.1"`, `host: "::ffff:127.0.0.1"`},
		"loopback network":   {`host: "127.0.0.1"`, `host: "127.0.0.0"`},
		"loopback broadcast": {`host: "127.0.0.1"`, `host: "127.255.255.255"`},
		"leading zero":       {`host: "127.0.0.1"`, `host: "127.0.0.01"`},
		"short form":         {`host: "127.0.0.1"`, `host: "127.1"`},
		"with port":          {`host: "127.0.0.1"`, `host: "127.0.0.1:8080"`},
		"space":              {`host: "127.0.0.1"`, `host: " 127.0.0.1"`},
		"next to loopback":   {`host: "127.0.0.1"`, `host: "128.0.0.1"`},
		"port zero":          {`port: 8080`, `port: 0`},
		"port too large":     {`port: 8080`, `port: 70000`},
		"services URL":       {`services_host: "192.168.50.1"`, `services_host: "http://192.168.50.1/"`},
		"no services":        {`services_host: "192.168.50.1"`, `services_host: ""`},
		"driver":             {`driver: "sqlite"`, `driver: "postgres"`},
		"memory database":    {`datasource: "server.db"`, `datasource: ":memory:"`},
		"absolute path":      {`datasource: "server.db"`, `datasource: "/var/server.db"`},
		"parent path":        {`datasource: "server.db"`, `datasource: "../server.db"`},
		"sqlite URI":         {`datasource: "server.db"`, `datasource: "file:server.db?mode=rwc"`},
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

// The game service may listen on any IPv4 loopback host address, 127.0.0.1 by default.
func TestServerHostAcceptsTheLoopbackRange(t *testing.T) {
	for _, host := range []string{"127.0.0.1", "127.0.0.2", "127.1.2.3", "127.255.255.254"} {
		c, err := load(t, strings.Replace(Default, `host: "127.0.0.1"`, `host: "`+host+`"`, 1))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Validate(); err != nil || c.Server.Host != host {
			t.Errorf("%s: %v", host, err)
		}
	}
}

// lan is the default configuration with the game service on a local network address, and other edits.
func lan(t *testing.T, edits ...string) *Config {
	t.Helper()
	text := strings.Replace(Default, `host: "127.0.0.1"`, `host: "192.168.1.20"`, 1)
	for i := 0; i+1 < len(edits); i += 2 {
		next := strings.Replace(text, edits[i], edits[i+1], 1)
		if next == text {
			t.Fatalf("%q not found", edits[i])
		}
		text = next
	}
	c, err := load(t, text)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestServerHostAcceptsPrivateAddresses(t *testing.T) {
	for _, host := range []string{"10.0.0.5", "172.16.0.1", "172.31.255.254", "192.168.1.20"} {
		c, err := load(t, strings.Replace(Default, `host: "127.0.0.1"`, `host: "`+host+`"`, 1))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Validate(); err != nil || !c.LAN() {
			t.Errorf("%s: LAN %v, %v", host, c.LAN(), err)
		}
	}
	if c, _ := load(t, Default); c.LAN() {
		t.Error("the default is on the LAN")
	}
	// On the LAN the game service is on 127.0.0.1 too, where the management page is.
	if _, err := lan(t, "port: 8080", "port: 8081").Validate(); err == nil || !strings.Contains(err.Error(), "management.port") {
		t.Errorf("both on 127.0.0.1:8081: %v", err)
	}
}

func TestAdvertised(t *testing.T) {
	const stock, own = `services_host: "192.168.50.1"`, "pa=127.0.0.1&ga=127.0.0.1&ping=ping://127.0.0.1"
	emulator := Advertised{"192.168.50.1", EmulatorKeepalive, "192.168.50.1"}
	for name, x := range map[string]struct {
		edits []string
		local Advertised
		lan   Advertised
	}{
		"other port": {nil, emulator, Advertised{"192.168.1.20:8080", own, "192.168.1.20"}},
		"port 80":    {[]string{"port: 8080", "port: 80"}, emulator, Advertised{"192.168.1.20", own, "192.168.1.20"}},
		"override": {[]string{stock, stock + "\n  lan_services_host: \"games.lan:81\""}, emulator,
			Advertised{"games.lan:81", own, "192.168.1.20"}},
		"emulators on the LAN": {[]string{stock, stock + "\n  lan_services_host: \"192.168.50.1\""}, emulator, emulator},
		"customized, emulators on the LAN": {[]string{stock, `services_host: "10.0.0.5:90"` + "\n  lan_services_host: \"192.168.50.1\""},
			Advertised{"10.0.0.5:90", EmulatorKeepalive, "192.168.50.1"}, emulator},
		"all customized, emulators on the LAN": {[]string{stock, `services_host: "10.0.0.5:90"` + "\n  lan_services_host: \"192.168.50.1\"",
			EmulatorKeepalive, "pa=1", `server_addr: "192.168.50.1"`, `server_addr: "10.0.0.6"`},
			Advertised{"10.0.0.5:90", "pa=1", "10.0.0.6"}, Advertised{"192.168.50.1", "pa=1", "10.0.0.6"}},
		"customized, override": {[]string{stock, `services_host: "10.0.0.5:90"` + "\n  lan_services_host: \"games.lan:81\""},
			Advertised{"10.0.0.5:90", EmulatorKeepalive, "192.168.50.1"}, Advertised{"games.lan:81", own, "192.168.1.20"}},
		"customized": {[]string{stock, `services_host: "10.0.0.5:90"`, EmulatorKeepalive, "pa=1", `server_addr: "192.168.50.1"`, `server_addr: ""`},
			Advertised{"10.0.0.5:90", "pa=1", ""}, Advertised{"10.0.0.5:90", "pa=1", ""}},
		"games' own keepalive": {[]string{EmulatorKeepalive, ""}, Advertised{"192.168.50.1", "", "192.168.50.1"},
			Advertised{"192.168.1.20:8080", "", "192.168.1.20"}},
	} {
		c := lan(t, x.edits...)
		if _, err := c.Validate(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if got := c.Advertised(false); got != x.local {
			t.Errorf("%s: this computer %+v", name, got)
		}
		if got := c.Advertised(true); got != x.lan {
			t.Errorf("%s: LAN %+v", name, got)
		}
	}
}

func TestSignInRequired(t *testing.T) {
	const management, remote = "management:\n", "\nremote:\n  enabled: true\n  host: \"0.0.0.0\"\n  port: 8443\n  names: [\"x\"]\n"
	for text, want := range map[string]bool{
		Default:          false,
		Default + remote: true,
		strings.Replace(Default, management, management+"  sign_in: true\n", 1):         true,
		strings.Replace(Default+remote, management, management+"  sign_in: false\n", 1): false,
	} {
		c, err := load(t, text)
		if err != nil {
			t.Fatal(err)
		}
		if got := c.SignInRequired(); got != want {
			t.Errorf("sign-in %v, want %v:\n%s", got, want, text[len(text)-80:])
		}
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

// A file without a management section, such as eamold's, gets the default management address.
func TestManagementDefaults(t *testing.T) {
	c, err := Load(filepath.Join("..", "..", "config.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Management.Host != "127.0.0.1" || c.Management.Port != 8081 {
		t.Fatalf("%+v", c.Management)
	}
}

func TestManagementAddressMustBeLoopback(t *testing.T) {
	for _, bad := range [][2]string{
		{`host: "127.0.0.1"
  port: 8081`, `host: "0.0.0.0"
  port: 8081`},
		{`host: "127.0.0.1"
  port: 8081`, `host: "192.168.1.10"
  port: 8081`},
		{`host: "127.0.0.1"
  port: 8081`, `host: "::1"
  port: 8081`},
		// Loopback, but not the management page's one origin.
		{`host: "127.0.0.1"
  port: 8081`, `host: "127.0.0.2"
  port: 8081`},
		{`host: "127.0.0.1"
  port: 8081`, `host: "localhost"
  port: 8081`},
		{"port: 8081", "port: 70000"},
		{"port: 8081", "port: 8080"},
	} {
		text := strings.Replace(Default, bad[0], bad[1], 1)
		if text == Default {
			t.Fatalf("%q not in the default configuration", bad[0])
		}
		c, err := load(t, text)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Validate(); err == nil || !strings.Contains(err.Error(), "management.") {
			t.Errorf("%q: %v", bad[1], err)
		}
	}
}

func settingsOf(t *testing.T, data []byte) Settings {
	t.Helper()
	c, err := Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	return c.Settings()
}

// Edit changes the values and nothing else, in both line-ending styles.
func TestEditKeepsTheRestOfTheFile(t *testing.T) {
	for _, newline := range []string{"\n", "\r\n"} {
		data := []byte(strings.ReplaceAll(Default, "\n", newline))
		s := settingsOf(t, data)
		s.Host, s.Port, s.ServicesHost, s.Keepalive, s.ShopServer, s.ManagementPort = "127.0.0.2", 9000, "10.0.0.5:80", `a"b\c #d: e`, "", 9001
		out, err := Edit(data, s)
		if err != nil {
			t.Fatal(err)
		}
		if got := settingsOf(t, out); got != s {
			t.Fatalf("got %+v, want %+v", got, s)
		}
		want := string(data)
		for _, r := range [][2]string{
			{`host: "127.0.0.1"`, `host: "127.0.0.2"`},
			{"port: 8080 #", "port: 9000 #"},
			{`services_host: "192.168.50.1"`, `services_host: "10.0.0.5:80"`},
			{`keepalive: "pa=192.168.0.1&ga=133.221.3.1&ping=ping://10.2.1.10"`, `keepalive: "a\"b\\c #d: e"`},
			{`server_addr: "192.168.50.1"`, `server_addr: ""`},
			{"port: 8081", "port: 9001"},
		} {
			want = strings.Replace(want, r[0], r[1], 1)
		}
		if string(out) != want {
			t.Fatalf("edited file:\n%s", out)
		}
	}
}

// Keys and sections the file lacks are added; empty optional values are not.
func TestEditAddsMissingKeys(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "config.yml"))
	if err != nil {
		t.Fatal(err)
	}
	s := settingsOf(t, data)
	s.ManagementPort = 9001
	out, err := Edit(data, s)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(out, data) || !strings.Contains(string(out[len(data):]), "management:") {
		t.Fatalf("edited file:\n%s", out)
	}
	if got := settingsOf(t, out); got != s {
		t.Fatalf("got %+v", got)
	}

	s.Keepalive = "pa=1"
	out, err = Edit(data, s)
	if err != nil {
		t.Fatal(err)
	}
	if got := settingsOf(t, out); got != s {
		t.Fatalf("keepalive added: %+v", got)
	}
}

func TestEditRefusesWhatItCannotEditInPlace(t *testing.T) {
	for _, text := range []string{
		"server: {host: \"127.0.0.1\", port: 8080, services_host: \"x\"}\ndatabase: {driver: sqlite, datasource: server.db}\n",
		strings.Replace(Default, `services_host: "192.168.50.1"`, "services_host: >-\n    192.168.50.1", 1),
	} {
		data := []byte(text)
		s := settingsOf(t, data)
		s.Port, s.ServicesHost = 9000, "changed"
		if out, err := Edit(data, s); err == nil {
			t.Errorf("edited:\n%s", out)
		}
	}
}

const remoteSection = `
remote:
  enabled: true
  host: "0.0.0.0"
  port: 8443
  names: ["server.example.lan", "192.168.1.20"]
`

func TestRemoteSection(t *testing.T) {
	// Off without the section, and with the default file's commented example.
	c, err := load(t, Default)
	if err != nil || c.Remote.Enabled {
		t.Fatalf("default: %v, enabled %v", err, c.Remote.Enabled)
	}
	c, err = load(t, Default+remoteSection)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Validate(); err != nil {
		t.Fatalf("valid remote section refused: %v", err)
	}
	for _, edit := range [][2]string{
		{`host: "0.0.0.0"`, `host: "server.example.lan"`},
		{`host: "0.0.0.0"`, `host: ""`},
		{`host: "0.0.0.0"`, `host: "fe80::1%eth0"`},
		{"port: 8443", "port: 8080"},
		{"port: 8443", "port: 8081"},
		{"port: 8443", "port: 0"},
		{`names: ["server.example.lan", "192.168.1.20"]`, `names: []`},
		{`names: ["server.example.lan", "192.168.1.20"]`, `names: ["bad_name.lan"]`},
		{`names: ["server.example.lan", "192.168.1.20"]`, `names: ["-x.lan"]`},
		{`names: ["server.example.lan", "192.168.1.20"]`, `names: ["a.lan", "A.lan"]`},
		{`names: ["server.example.lan", "192.168.1.20"]`, `names: ["http://a.lan"]`},
		{`names: ["server.example.lan", "192.168.1.20"]`, `names: ["*.lan"]`},
	} {
		text := Default + strings.Replace(remoteSection, edit[0], edit[1], 1)
		c, err := load(t, text)
		if err != nil {
			t.Fatalf("%v: %v", edit, err)
		}
		if _, err := c.Validate(); err == nil || !strings.Contains(err.Error(), "remote.") {
			t.Errorf("%v accepted: %v", edit, err)
		}
	}
	// Disabled, the section is not checked: an incomplete one can wait in the file.
	c, err = load(t, Default+"\nremote:\n  enabled: false\n  port: 8080\n")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Validate(); err != nil {
		t.Fatalf("disabled section checked: %v", err)
	}
}

func TestCabinetInactiveAfter(t *testing.T) {
	const line = "  # cabinet_inactive_after: 420"
	for value, want := range map[string]int{"": 420, "0": 420, "60": 60, "86400": 86400, "59": -1, "86401": -1, "-1": -1} {
		text := Default
		if value != "" {
			text = strings.Replace(Default, line, "  cabinet_inactive_after: "+value, 1)
		}
		c, err := load(t, text)
		if err != nil {
			t.Fatal(err)
		}
		_, err = c.Validate()
		if want < 0 {
			if err == nil || !strings.Contains(err.Error(), "management.cabinet_inactive_after") {
				t.Errorf("%s: %v", value, err)
			}
		} else if err != nil || c.Management.CabinetInactiveAfter != want {
			t.Errorf("%q: %d %v", value, c.Management.CabinetInactiveAfter, err)
		}
	}
	// Editing other settings keeps it.
	data := []byte(strings.Replace(Default, line, "  cabinet_inactive_after: 900", 1))
	s := settingsOf(t, data)
	s.ManagementPort = 9001
	out, err := Edit(data, s)
	if err != nil {
		t.Fatal(err)
	}
	if c, err := Parse(out); err != nil || c.Management.CabinetInactiveAfter != 900 || c.Management.Port != 9001 {
		t.Fatalf("after an edit: %+v %v", c, err)
	}
}
