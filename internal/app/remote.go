package app

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/StillJC/e-AmuseLink/internal/config"
	"github.com/StillJC/e-AmuseLink/internal/datadir"
	"github.com/StillJC/e-AmuseLink/internal/remote"
)

// RemoteStatus describes the remote listener while the game service runs.
type RemoteStatus struct {
	Enabled          bool
	Address          string   // the bound listener, while running
	Names            []string // the names the server's certificate gives
	ServerExpires    time.Time
	Authority        string // the authority certificate's SHA-256, which clients' credentials carry
	AuthorityExpires time.Time
	// Since the listener started; see remote.Stats.
	HandshakeFailures uint64
	NotAuthorized     uint64
}

// RemoteClient is one issued credential with what the running listener has seen of it.
type RemoteClient struct {
	remote.Client
	State   string // authorized, expired or revoked
	Unsaved bool   // revoked, but not saved in the credentials list (see RemoteUnsaved)
	remote.ClientActivity
}

// listenRemote prepares the authority, the server's certificate and the credentials list, and binds the remote
// listener. Called by start, holding op.
func (a *App) listenRemote(cfg *config.Config, h http.Handler) (*remote.Server, RemoteStatus, error) {
	a.remoteMu.Lock()
	defer a.remoteMu.Unlock()
	now := time.Now()
	auth, err := a.authority(true, now)
	if err != nil {
		return nil, RemoteStatus{}, fmt.Errorf("remote connections: %w", err)
	}
	cert, renewed, err := auth.ServerCertificate(cfg.Remote.Names, now)
	if err != nil {
		return nil, RemoteStatus{}, fmt.Errorf("remote connections: server certificate: %w", err)
	}
	if renewed {
		a.log.Printf("remote: issued the server's certificate for %s, valid until %s",
			strings.Join(cfg.Remote.Names, ", "), cert.Leaf.NotAfter.Format(time.DateOnly))
	}
	reg, err := a.openRegistry()
	if err != nil {
		return nil, RemoteStatus{}, fmt.Errorf("remote connections: %w", err)
	}
	address := net.JoinHostPort(cfg.Remote.Host, strconv.Itoa(cfg.Remote.Port))
	srv, err := remote.Listen(remote.Options{Address: address, Certificate: cert, Authority: auth.Cert, Registry: reg,
		Handler: h, Logger: a.log})
	if err != nil {
		return nil, RemoteStatus{}, fmt.Errorf("remote connections cannot listen on %s (is another program using the "+
			"port?): %w", address, err)
	}
	if time.Until(auth.Expires()) < 180*24*time.Hour {
		a.log.Printf("warning: remote: the client authority ends on %s, and every credential with it; see "+
			"docs/REMOTE.md, \"Lost, damaged or expired authority\"", auth.Expires().Format(time.DateOnly))
	}
	return srv, RemoteStatus{Enabled: true, Address: srv.Address(), Names: cfg.Remote.Names,
		ServerExpires: cert.Leaf.NotAfter, Authority: auth.Fingerprint(), AuthorityExpires: auth.Expires()}, nil
}

// authority opens the data folder's client authority, making it when create is set and there is none. Holding
// remoteMu.
func (a *App) authority(create bool, now time.Time) (*remote.Authority, error) {
	if a.dir == nil {
		return nil, errors.New("closed")
	}
	dir := a.dir.Join(remote.Dir)
	if create {
		var err error
		if dir, err = a.dir.Folder(remote.Dir); err != nil {
			return nil, err
		}
	}
	if err := privateRemote(dir); err != nil {
		return nil, err
	}
	auth, created, err := remote.OpenAuthority(dir, create, now)
	if err != nil {
		return nil, err
	}
	if created {
		a.log.Printf("remote: made the client authority in %s (SHA-256 %s)", dir, auth.Fingerprint())
		for _, w := range datadir.PrivacyWarnings(dir) {
			a.log.Printf("warning: %s", w)
		}
	}
	return auth, nil
}

// privateRemote refuses a remote folder, or a file in it, that other users of the computer can read or change:
// whoever reads the keys can authorize clients or pose as this server, and whoever changes the files can replace
// the authority. A folder e-AmuseLink made is private; one that existed before is checked, never assumed to be,
// and its access is not changed.
func privateRemote(dir string) error {
	paths := []string{dir}
	if entries, err := os.ReadDir(dir); err == nil {
		for _, e := range entries {
			paths = append(paths, filepath.Join(dir, e.Name()))
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, p := range paths {
		who, err := datadir.Exposure(p)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("could not check who can open %s, so its keys are not used: %w", p, err)
		}
		if who != "" {
			return fmt.Errorf("%s can be read or changed by %s, so remote connections will not use the keys there. "+
				"Make it open only to your account (see docs/REMOTE.md, \"Keeping the remote folder private\") and "+
				"try again; if the keys may have been copied, start a new authority", p, who)
		}
	}
	return nil
}

// openRegistry reads the credentials list when first needed. Holding remoteMu.
func (a *App) openRegistry() (*remote.Registry, error) {
	if a.registry == nil {
		if a.dir == nil {
			return nil, errors.New("closed")
		}
		path := a.dir.Join(remote.Dir, remote.ClientsFile)
		if err := privateRemote(filepath.Dir(path)); err != nil {
			return nil, err
		}
		reg, err := remote.OpenRegistry(path)
		if err != nil {
			return nil, err
		}
		for _, n := range reg.Notes() {
			a.log.Printf("remote: %s", n)
		}
		if ids, err := reg.Unsaved(); err != nil {
			a.log.Printf("warning: remote: revocation of %s not saved: %v", strings.Join(ids, ", "), err)
		}
		a.registry = reg
		a.setStatus(func(s *Status) { s.registry = reg }) // for Status, which must not wait for remoteMu
	}
	return a.registry, nil
}

// RemoteAuthority returns the client authority's name and certificate fingerprint, or an error when there is none.
func (a *App) RemoteAuthority() (name, fingerprint string, err error) {
	a.remoteMu.Lock()
	defer a.remoteMu.Unlock()
	auth, err := a.authority(false, time.Now())
	if err != nil {
		return "", "", err
	}
	return auth.Cert.Subject.CommonName, auth.Fingerprint(), nil
}

// AuthorizeRemote issues and records a credential for a client and returns it with its credential file's contents,
// which hold the client's private key. The server keeps no copy of the key: the caller delivers the file, and if it
// cannot, revokes the credential.
func (a *App) AuthorizeRemote(name string, days int) (remote.Client, []byte, error) {
	a.remoteMu.Lock()
	defer a.remoteMu.Unlock()
	if err := remote.CheckName(name); err != nil {
		return remote.Client{}, nil, err
	}
	now := time.Now()
	auth, err := a.authority(true, now)
	if err != nil {
		return remote.Client{}, nil, err
	}
	reg, err := a.openRegistry()
	if err != nil {
		return remote.Client{}, nil, err
	}
	issued, err := auth.IssueClient(name, days, now)
	if err != nil {
		return remote.Client{}, nil, err
	}

	// Where clients connect, for the file's description, when the configuration says.
	var at remote.Endpoint
	if cfg, err := config.Load(a.dir.Join(datadir.ConfigFile)); err == nil && len(cfg.Remote.Names) > 0 {
		at = remote.Endpoint{Names: cfg.Remote.Names, Port: cfg.Remote.Port}
	}

	if err := reg.Add(issued.Client); err != nil {
		return remote.Client{}, nil, err
	}
	a.log.Printf("remote: issued client credential %s, valid until %s", issued.Client.ID,
		issued.Client.Expires.Format(time.DateOnly))
	return issued.Client, auth.Credential(issued, at), nil
}

// CredentialFileName is a file name for a client's credential file.
func CredentialFileName(c remote.Client) string {
	return strings.ReplaceAll(c.Name, " ", "-") + "-" + c.ID + ".pem"
}

// RevokeRemote revokes a client credential. It takes effect at once, for connections already open too.
func (a *App) RevokeRemote(id string) (remote.Client, error) {
	a.remoteMu.Lock()
	defer a.remoteMu.Unlock()
	reg, err := a.openRegistry()
	if err != nil {
		return remote.Client{}, err
	}
	c, err := reg.Revoke(id, time.Now())
	var notSaved *remote.NotSavedError
	if errors.As(err, &notSaved) {
		a.log.Printf("warning: remote: client credential %s revoked but not saved: %v", c.ID, notSaved.Err)
		return c, err
	}
	if err != nil {
		return c, err
	}
	a.log.Printf("remote: revoked client credential %s", c.ID)
	return c, nil
}

// RemoteUnsaved returns the credentials whose revocation holds but is not saved, and the last save's error; nil if
// everything is saved or the list has not been read.
func (a *App) RemoteUnsaved() ([]string, error) {
	a.remoteMu.Lock()
	reg := a.registry
	a.remoteMu.Unlock()
	if reg == nil {
		return nil, nil
	}
	return reg.Unsaved()
}

// SaveRemote saves the credentials list if changes in force are not saved.
func (a *App) SaveRemote() error {
	a.remoteMu.Lock()
	defer a.remoteMu.Unlock()
	if a.registry == nil {
		return nil
	}
	ids, _ := a.registry.Unsaved()
	if err := a.registry.Save(); err != nil {
		a.log.Printf("warning: remote: the credentials list still cannot be saved: %v", err)
		return err
	}
	if len(ids) > 0 {
		a.log.Printf("remote: saved the revocation of %s", strings.Join(ids, ", "))
	}
	return nil
}

// RemoteClients lists the issued credentials, newest first, with what the running remote listener has seen of each.
func (a *App) RemoteClients() ([]RemoteClient, error) {
	a.remoteMu.Lock()
	reg, err := a.openRegistry()
	a.remoteMu.Unlock()
	if err != nil {
		return nil, err
	}
	var activity map[string]remote.ClientActivity
	a.statusMu.Lock()
	srv := a.status.remote
	a.statusMu.Unlock()
	if srv != nil {
		activity = srv.Activity()
	}
	now := time.Now()
	list := reg.List()
	unsaved := map[string]bool{}
	if ids, err := reg.Unsaved(); err != nil {
		for _, id := range ids {
			unsaved[id] = true
		}
	}
	out := make([]RemoteClient, 0, len(list))
	for i := len(list) - 1; i >= 0; i-- {
		c := list[i]
		out = append(out, RemoteClient{Client: c, State: c.State(now), Unsaved: unsaved[c.ID],
			ClientActivity: activity[c.ID]})
	}
	return out, nil
}
