package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

type Config struct {
	Server struct {
		Host string `yaml:"host"`
		Port int    `yaml:"port"`

		ServicesUrl string `yaml:"services_host"`
		// When set, what games that connect over the LAN are told instead; see Advertised.
		LANServicesHost string `yaml:"lan_services_host"`

		// Kept so that existing configuration files still load. Request and response payload capture was removed;
		// see Validate.
		Logging bool `yaml:"logging"`

		// When set, the keepalive URL given to every game in place of its service's own.
		Keepalive string `yaml:"keepalive"`
	} `yaml:"server"`

	// The browser management interface. A file without this section gets ManagementHost and ManagementPort.
	Management struct {
		Host string `yaml:"host"`
		Port int    `yaml:"port"`
		// Seconds after its last request that a cabinet is shown as inactive; CabinetInactiveAfter when not given.
		CabinetInactiveAfter int `yaml:"cabinet_inactive_after"`
		// Whether the page needs signing in to with an access link; see SignInRequired.
		SignIn *bool `yaml:"sign_in"`
	} `yaml:"management"`

	// The listener for other computers: TLS, open only to clients holding a credential this server issued. Off
	// unless enabled; a file without this section has it off. See docs/REMOTE.md.
	Remote struct {
		Enabled bool   `yaml:"enabled"`
		Host    string `yaml:"host"`
		Port    int    `yaml:"port"`
		// The host names and addresses clients connect with, which the server's certificate names.
		Names []string `yaml:"names"`
	} `yaml:"remote"`

	Database struct {
		Driver     string `yaml:"driver"`
		DataSource string `yaml:"datasource"`
	} `yaml:"database"`

	EemallShopServer struct {
		ServerAddress string `yaml:"server_addr"`
	} `yaml:"eemall_shopserver"`

	Static struct {
		ExposeFolders bool `yaml:"expose_folders"`

		Folders []struct {
			StaticPath string  `yaml:"path"`
			DataPath   string  `yaml:"datapath"`
			FileList   *string `yaml:"filelist"`
		} `yaml:"folder"`
	} `yaml:"static"`
}

// ArcadeDuck's virtual network: what the default configuration gives games. The addresses mean something only inside
// the emulator, which answers for them itself, so they are not given to games that connect over the LAN.
const (
	EmulatorServicesHost = "192.168.50.1"
	EmulatorKeepalive    = "pa=192.168.0.1&ga=133.221.3.1&ping=ping://10.2.1.10"
)

// The keepalive for games on the LAN when the configuration has the emulator's: the cabinet itself, as in eamold's own
// services. On a real network EmulatorKeepalive would have a cabinet ping an address on the Internet, and this server's
// own address would need its firewall to let pings in. No ntp entry: with none, the games in ArcadeDuck ran as usual.
const lanKeepalive = "pa=127.0.0.1&ga=127.0.0.1&ping=ping://127.0.0.1"

// LAN reports whether the game service listens on an address of the local network (server.host). It then also listens
// on 127.0.0.1, at the same port, for emulators on this computer.
func (c *Config) LAN() bool {
	a, err := netip.ParseAddr(c.Server.Host)
	return err == nil && !a.IsLoopback()
}

// SignInRequired reports whether the management page asks for an access link: as management.sign_in says or, when it
// is not given, only with remote connections enabled.
func (c *Config) SignInRequired() bool {
	if c.Management.SignIn != nil {
		return *c.Management.SignIn
	}
	return c.Remote.Enabled
}

// Advertised is what games are told of addresses.
type Advertised struct {
	Services   string // the host, with a port unless it is 80, of every service in services.get
	Keepalive  string // "" for each game's own
	ShopServer string // ee'mall's, an address without a port
}

// Advertised returns what games that connect over the LAN are told, or all others: those on this computer and those of
// remote clients, which reach the server through an emulator's virtual network. For the others it is what the
// configuration says. For the LAN, the services' address is, first to last:
//   - server.lan_services_host, when it is given;
//   - server.services_host, when it is not the emulator's: the operator chose it;
//   - the address and port the game service listens on.
//
// The keepalive and the shop server are as configured, unless they are still the emulator's: then they are replaced by
// ones that work on a real network. With lan_services_host set to the emulator's address, what connects has a virtual
// network like the emulator's, where they work, and they are not replaced.
func (c *Config) Advertised(lan bool) Advertised {
	a := Advertised{c.Server.ServicesUrl, c.Server.Keepalive, c.EemallShopServer.ServerAddress}
	if !lan {
		return a
	}
	if c.Server.LANServicesHost != "" {
		a.Services = c.Server.LANServicesHost
	} else if a.Services == EmulatorServicesHost {
		a.Services = c.Server.Host
		if c.Server.Port != 80 {
			a.Services = net.JoinHostPort(c.Server.Host, strconv.Itoa(c.Server.Port))
		}
	}
	if c.Server.LANServicesHost == EmulatorServicesHost {
		return a
	}
	if a.Keepalive == EmulatorKeepalive {
		a.Keepalive = lanKeepalive
	}
	if a.ShopServer == EmulatorServicesHost {
		a.ShopServer = c.Server.Host
	}
	return a
}

// The configuration written on first run. It matches the ArcadeDuck emulator's System 573 network unit: the
// emulated cabinet reaches the service host 192.168.50.1 on its virtual LAN, and ArcadeDuck connects that address to
// [ArcadeSystem573] NetworkUnitServer, 127.0.0.1:8080 by default.
const Default = `# e-AmuseLink configuration.
#
# By default the game service listens on this computer only. For cabinets and emulators on your local network,
# set host to this computer's address there, on the Configuration page or here: a private IPv4 address
# (10.x.x.x, 172.16.x.x to 172.31.x.x, 192.168.x.x). Games that connect there are then told that address, not
# the emulator addresses below, and programs on this computer still connect to 127.0.0.1. The original protocol
# has no usable authentication: use it on a network you trust and never forward it from the Internet. See
# docs/LAN.md; original cabinets need port 80.
server:
  host: "127.0.0.1"
  port: 8080 # ArcadeDuck: [ArcadeSystem573] NetworkUnitServer = 127.0.0.1:8080
  services_host: "192.168.50.1" # The address the emulated cabinet reaches this server at
  # lan_services_host: "" # Only if games on the LAN need another address than host and port
  logging: false # No longer used: request and response payloads are never written to disk
  # The game's own NETWORK CHECK addresses. ArcadeDuck answers them on its virtual LAN and never sends
  # traffic to them: the router always, the other two only while this server accepts connections.
  keepalive: "pa=192.168.0.1&ga=133.221.3.1&ping=ping://10.2.1.10"

# The management page in your browser. It is on this computer only, always, and open to anyone using it.
management:
  host: "127.0.0.1"
  port: 8081
  # cabinet_inactive_after: 420 # Seconds without a request before the Cabinets page shows a cabinet as inactive
  # sign_in: true # Ask for the access link shown at start. Without this line, only with remote connections enabled.
  # Changing sign_in, or remote.enabled without it, needs e-AmuseLink itself to be shut down and started again

database:
  driver: "sqlite"
  datasource: "server.db" # Inside the data folder

eemall_shopserver:
  server_addr: "192.168.50.1"

static:
  expose_folders: false

# Remote connections from other computers, off by default. Only clients holding a credential from this server
# are accepted, over TLS; the management page stays on this computer. See docs/REMOTE.md before enabling.
# remote:
#   enabled: true
#   host: "0.0.0.0" # The address to listen on: one of this computer's, or 0.0.0.0 or :: for all
#   port: 8443
#   names: ["server.example.lan", "192.168.1.20"] # The names and addresses clients connect with
`

// The management interface's address when the configuration does not give one.
const (
	ManagementHost = "127.0.0.1"
	ManagementPort = 8081
)

// CabinetInactiveAfter is management.cabinet_inactive_after when the configuration does not give it, in seconds.
//
// GuitarFreaks 11th Mix and DrumMania 10th Mix send pcbtracker.alive every 180 seconds from power-on, and services.get
// every 300, in attract mode and during a game alike: that was the longest gap between requests in recorded sessions
// of the games in ArcadeDuck. 420 seconds is two of those intervals and a minute, so one lost request does not show a
// cabinet as inactive. The other games' intervals have not been measured.
const (
	CabinetInactiveAfter    = 420
	minCabinetInactiveAfter = 60
	maxCabinetInactiveAfter = 24 * 60 * 60
)

// Configuration files are small; a larger file is not one.
const maxConfigBytes = 1 << 20

// Load reads and decodes the configuration file at path. Unknown keys are errors, so that a misspelled key is not
// silently ignored. Call Validate before use.
func Load(path string) (*Config, error) {
	data, err := ReadFile(path)
	if err != nil {
		return nil, err
	}
	c, err := Parse(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

// ReadFile reads a configuration file, refusing one larger than any configuration.
func ReadFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, maxConfigBytes+1))
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	if len(data) > maxConfigBytes {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, maxConfigBytes)
	}
	return data, nil
}

// Parse decodes a configuration file's contents; see Load.
func Parse(data []byte) (*Config, error) {
	var c Config
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&c); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("the file is empty")
		}
		return nil, err
	}
	if c.Management.Host == "" {
		c.Management.Host = ManagementHost
	}
	if c.Management.Port == 0 {
		c.Management.Port = ManagementPort
	}
	if c.Management.CabinetInactiveAfter == 0 {
		c.Management.CabinetInactiveAfter = CabinetInactiveAfter
	}
	return &c, nil
}

// Validate checks the configuration before any service is opened. It returns warnings for settings that are
// accepted but have no effect.
func (c *Config) Validate() (warnings []string, err error) {
	var problems []string
	bad := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }

	if err := CheckServerHost(c.Server.Host); err != nil {
		bad("server.host %q: %v", c.Server.Host, err)
	}
	if c.Server.Port < 1 || c.Server.Port > 65535 {
		bad("server.port %d: must be 1 to 65535", c.Server.Port)
	}
	// One address, so that the management page has one origin: its Host check, access links and session cookie
	// all use 127.0.0.1.
	if c.Management.Host != ManagementHost {
		bad("management.host %q: only %s is allowed; the management page is not offered to other machines",
			c.Management.Host, ManagementHost)
	}
	if c.Management.Port < 1 || c.Management.Port > 65535 {
		bad("management.port %d: must be 1 to 65535", c.Management.Port)
	} else if c.Management.Port == c.Server.Port && (c.Management.Host == c.Server.Host || c.LAN()) {
		bad("management.port %d: the game service uses that port on this computer; choose another", c.Management.Port)
	}
	if n := c.Management.CabinetInactiveAfter; n < minCabinetInactiveAfter || n > maxCabinetInactiveAfter {
		bad("management.cabinet_inactive_after %d: must be %d to %d seconds", n, minCabinetInactiveAfter,
			maxCabinetInactiveAfter)
	}
	if err := checkHost(c.Server.ServicesUrl, false); err != nil {
		bad("server.services_host %q: %v", c.Server.ServicesUrl, err)
	}
	if err := checkHost(c.Server.LANServicesHost, true); err != nil {
		bad("server.lan_services_host %q: %v", c.Server.LANServicesHost, err)
	}
	if len(c.Server.Keepalive) > 512 || hasControl(c.Server.Keepalive) {
		bad("server.keepalive: must be at most 512 printable characters")
	}
	if c.Server.Logging {
		warnings = append(warnings, "server.logging is set but has no effect: e-AmuseLink never writes request or "+
			"response payloads, which can contain card numbers, PINs and player data")
	}

	if c.Database.Driver != "sqlite" {
		bad("database.driver %q: only \"sqlite\" is supported", c.Database.Driver)
	}
	if err := checkDataSource(c.Database.DataSource); err != nil {
		bad("database.datasource %q: %v", c.Database.DataSource, err)
	}

	if c.Remote.Enabled {
		c.validateRemote(bad)
	}

	if err := checkHost(c.EemallShopServer.ServerAddress, true); err != nil {
		bad("eemall_shopserver.server_addr %q: %v", c.EemallShopServer.ServerAddress, err)
	}

	for i, folder := range c.Static.Folders {
		if !strings.HasPrefix(folder.StaticPath, "/") || hasControl(folder.StaticPath) {
			bad("static.folder[%d].path %q: must be a URL path starting with /", i, folder.StaticPath)
		}
		if folder.DataPath == "" {
			bad("static.folder[%d].datapath: required", i)
		}
		if folder.FileList != nil && *folder.FileList == "" {
			bad("static.folder[%d].filelist: empty", i)
		}
	}

	if len(problems) > 0 {
		return warnings, errors.New("invalid configuration:\n  " + strings.Join(problems, "\n  "))
	}
	return warnings, nil
}

// CheckServerHost accepts the addresses the game service may listen on, in their usual dotted form: an IPv4 loopback
// address (127.0.0.0/8) other than the range's network and broadcast addresses, or a private IPv4 address (RFC 1918),
// which the operator chose as this computer's on a local network. The original game protocol has no usable
// authentication, so an address that means every interface, or a public one, is refused. Whether the address can be
// used is known when the game service starts: a private one must be this computer's, and of the loopback range macOS
// has only 127.0.0.1 unless more are added to lo0.
func CheckServerHost(host string) error {
	a, err := netip.ParseAddr(host)
	if err != nil || !a.Is4() || !a.IsLoopback() && !a.IsPrivate() || a.String() != host {
		return errors.New("must be 127.0.0.1 (or another address from 127.0.0.1 to 127.255.255.254) for this computer " +
			"only, or this computer's private IPv4 address on your local network (10.x.x.x, 172.16.x.x to 172.31.x.x " +
			"or 192.168.x.x); the original game protocol is not safe to offer anywhere else")
	}
	if b := a.As4(); b == [4]byte{127, 0, 0, 0} || b == [4]byte{127, 255, 255, 255} {
		return errors.New("127.0.0.0 and 127.255.255.255 are not host addresses; use one such as 127.0.0.1")
	}
	return nil
}

// The most names the server's certificate is given.
const maxRemoteNames = 16

func (c *Config) validateRemote(bad func(string, ...any)) {
	if a, err := netip.ParseAddr(c.Remote.Host); err != nil || a.Zone() != "" || a.String() != c.Remote.Host {
		bad("remote.host %q: must be an IP address of this computer, or 0.0.0.0 or :: for all of them", c.Remote.Host)
	}
	switch {
	case c.Remote.Port < 1 || c.Remote.Port > 65535:
		bad("remote.port %d: must be 1 to 65535", c.Remote.Port)
	case c.Remote.Port == c.Server.Port:
		bad("remote.port %d: the game service uses that port on this computer; choose another", c.Remote.Port)
	case c.Remote.Port == c.Management.Port:
		bad("remote.port %d: the management page uses that port; choose another", c.Remote.Port)
	}
	if len(c.Remote.Names) == 0 || len(c.Remote.Names) > maxRemoteNames {
		bad("remote.names: give 1 to %d host names or addresses that clients connect with", maxRemoteNames)
	}
	seen := map[string]bool{}
	for _, n := range c.Remote.Names {
		if err := checkRemoteName(n); err != nil {
			bad("remote.names %q: %v", n, err)
		} else if seen[strings.ToLower(n)] {
			bad("remote.names %q: given twice", n)
		}
		seen[strings.ToLower(n)] = true
	}
}

// checkRemoteName accepts a DNS host name or an IP address, as a certificate names a server.
func checkRemoteName(n string) error {
	if a, err := netip.ParseAddr(n); err == nil {
		if a.Zone() != "" || a.String() != n {
			return errors.New("write the address in its usual form, without a zone")
		}
		return nil
	}
	if len(n) > 253 {
		return errors.New("too long for a host name")
	}
	for _, label := range strings.Split(n, ".") {
		if len(label) < 1 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return errors.New("must be a host name (letters, digits and dashes, in dot-separated parts) or an IP address")
		}
		for _, r := range label {
			if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-') {
				return errors.New("must be a host name (letters, digits and dashes, in dot-separated parts) or an IP address")
			}
		}
	}
	return nil
}

// checkHost accepts a host name or address with an optional port, the form games are given in service URLs.
func checkHost(value string, allowEmpty bool) error {
	if value == "" {
		if allowEmpty {
			return nil
		}
		return errors.New("required")
	}
	if len(value) > 255 || hasControl(value) || strings.ContainsAny(value, " /\\?#@") {
		return errors.New("must be a host name or address with an optional :port, without a scheme or path")
	}
	host := value
	if h, port, err := net.SplitHostPort(value); err == nil {
		host = h
		if port == "" {
			return errors.New("empty port")
		}
	}
	if host == "" {
		return errors.New("empty host")
	}
	return nil
}

// The database is a file inside the data folder, so that the folder's lock covers it and a backup of the folder
// is complete.
func checkDataSource(value string) error {
	switch {
	case value == "":
		return errors.New("required")
	case strings.HasPrefix(value, ":memory:"), strings.HasPrefix(value, "file:"):
		return errors.New("in-memory databases and SQLite URIs are not supported; name a file inside the data folder")
	case strings.Contains(value, "?"):
		return errors.New("connection parameters are not supported; name a file inside the data folder")
	case !filepath.IsLocal(value):
		return errors.New("must be a path inside the data folder (relative, without ..)")
	}
	return nil
}

func hasControl(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}
