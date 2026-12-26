package app

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/netip"
	"strconv"
	"strings"

	"github.com/StillJC/e-AmuseLink/internal/config"
)

// LANAddress is an address of this computer that the game service can be offered to a local network on.
type LANAddress struct {
	Address   string
	Interface string // the system's name for the network connection
}

// LANAddresses lists this computer's private IPv4 addresses on connections that are up.
func LANAddresses() []LANAddress {
	var out []LANAddress
	interfaces, _ := net.Interfaces()
	for _, i := range interfaces {
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagLoopback != 0 {
			continue
		}
		addresses, _ := i.Addrs()
		for _, a := range addresses {
			if p, err := netip.ParsePrefix(a.String()); err == nil && p.Addr().Is4() && p.Addr().IsPrivate() {
				out = append(out, LANAddress{p.Addr().String(), i.Name})
			}
		}
	}
	return out
}

// listenGame binds the game service: the configured address and, when that is on the local network, also 127.0.0.1,
// so that emulators on this computer keep working. One server serves both.
func (a *App) listenGame(cfg *config.Config) ([]net.Listener, error) {
	hosts := []string{cfg.Server.Host}
	if cfg.LAN() {
		var have []string
		found := false
		for _, l := range a.lanAddresses() {
			have = append(have, l.Address+" ("+l.Interface+")")
			found = found || l.Address == cfg.Server.Host
		}
		if !found {
			now := "It has no local network address now"
			if len(have) > 0 {
				now = "Its local network addresses now: " + strings.Join(have, ", ")
			}
			return nil, fmt.Errorf("server.host %s is not an address of this computer. %s. Choose one on the "+
				"Configuration page, or 127.0.0.1 for this computer only", cfg.Server.Host, now)
		}
		hosts = append(hosts, "127.0.0.1")
	}

	var lns []net.Listener
	for i, host := range hosts {
		address := net.JoinHostPort(host, strconv.Itoa(cfg.Server.Port))
		ln, err := a.listen("tcp4", address)
		if err != nil {
			for _, l := range lns {
				l.Close()
			}
			why := "is another server using the port?"
			if errors.Is(err, fs.ErrPermission) {
				why = "this account may not use the port; Linux reserves those below 1024, see docs/LAN.md"
			}
			if i > 0 {
				why += "; it is also used there, for emulators on this computer"
			}
			return nil, fmt.Errorf("game service cannot listen on %s (%s): %w", address, why, err)
		}
		if a.wrapListener != nil {
			ln = a.wrapListener(ln)
		}
		lns = append(lns, ln)
	}
	return lns, nil
}
