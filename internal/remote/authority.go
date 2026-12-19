// Package remote is the game service's listener for other computers: TLS, with the server and each authorized client
// identified by a certificate from an authority that belongs to this e-AmuseLink's data folder. The original game
// protocol travels inside it unchanged. See docs/REMOTE.md and docs/REMOTE_CLIENT.md.
package remote

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Files in the data folder's remote folder. The two keys are private: whoever holds the authority's key can
// authorize clients, and whoever holds the server's can pose as this server to its clients.
const (
	Dir               = "remote"
	authorityKeyFile  = "authority.key"
	authorityCertFile = "authority.crt"
	serverKeyFile     = "server.key"
	serverCertFile    = "server.crt"
)

const (
	authorityLifetime = 10 * 365 * 24 * time.Hour
	serverLifetime    = 397 * 24 * time.Hour
	// The server's certificate is replaced at start when less than this is left. Clients trust the authority, not
	// the certificate, so replacing it needs nothing from them.
	serverRenewBefore = 30 * 24 * time.Hour

	DefaultClientDays = 365
	MaxClientDays     = 3650
)

// Authority is the data folder's certificate authority: it signs the server's certificate and the clients'.
type Authority struct {
	dir     string
	Cert    *x509.Certificate
	certPEM []byte
}

// ErrNoAuthority is OpenAuthority's error when there is no authority and none is to be made.
var ErrNoAuthority = errors.New("no client has been authorized yet")

// recoveryHint points to the manual recovery of an authority, which is never replaced automatically.
const recoveryHint = `see docs/REMOTE.md, "Lost, damaged or expired authority"`

// OpenAuthority reads the authority in dir and checks it: its certificate must be a valid, current authority
// certificate able to sign the server's and the clients' certificates, and its key must be readable and match it.
// When there is none and create is set, it makes one; created says so. Nothing that suggests an authority existed
// is a reason to make a new one, which would silently cut off every client: a certificate without its key, a key
// without its certificate, or the server's certificate or the credentials list left from an earlier authority are
// errors instead.
func OpenAuthority(dir string, create bool, now time.Time) (a *Authority, created bool, err error) {
	certPath, keyPath := filepath.Join(dir, authorityCertFile), filepath.Join(dir, authorityKeyFile)
	certPEM, certErr := readSmall(certPath)
	_, keyErr := os.Stat(keyPath)
	switch {
	case certErr == nil && keyErr == nil:
		cert, err := parseCertificate(certPEM)
		if err != nil {
			return nil, false, fmt.Errorf("%s is damaged (%v); %s", certPath, err, recoveryHint)
		}
		a := &Authority{dir: dir, Cert: cert, certPEM: certPEM}
		if err := a.check(now); err != nil {
			return nil, false, fmt.Errorf("%s: %w; %s", certPath, err, recoveryHint)
		}
		if _, err := a.key(); err != nil {
			return nil, false, fmt.Errorf("%w; %s", err, recoveryHint)
		}
		return a, false, nil
	case errors.Is(certErr, fs.ErrNotExist) && errors.Is(keyErr, fs.ErrNotExist):
		var left []string
		for _, f := range []string{ClientsFile, serverCertFile, serverKeyFile} {
			if _, err := os.Lstat(filepath.Join(dir, f)); err == nil {
				left = append(left, f)
			}
		}
		if len(left) > 0 {
			return nil, false, fmt.Errorf("the authority (%s and %s) is missing from %s, which still holds %s from it. "+
				"A new authority would cut off every client without saying so, so none is made; %s",
				authorityCertFile, authorityKeyFile, dir, strings.Join(left, ", "), recoveryHint)
		}
		if !create {
			return nil, false, ErrNoAuthority
		}
	case certErr != nil && !errors.Is(certErr, fs.ErrNotExist):
		return nil, false, certErr
	case keyErr != nil && !errors.Is(keyErr, fs.ErrNotExist):
		return nil, false, keyErr
	default:
		return nil, false, fmt.Errorf("%s holds only half of the authority (%s and %s belong together); %s",
			dir, authorityCertFile, authorityKeyFile, recoveryHint)
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, false, err
	}
	tag, err := randomHex(4)
	if err != nil {
		return nil, false, err
	}
	serial, err := randomSerial()
	if err != nil {
		return nil, false, err
	}
	template := &x509.Certificate{
		SerialNumber: serial,
		// A tag of its own, so that two servers' authorities are told apart.
		Subject:               pkix.Name{CommonName: "e-AmuseLink authority " + tag},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(authorityLifetime),
		IsCA:                  true,
		BasicConstraintsValid: true,
		MaxPathLenZero:        true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return nil, false, err
	}
	keyPEM, err := encodeKey(key)
	if err != nil {
		return nil, false, err
	}
	certPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if err := writeNew(keyPath, keyPEM); err != nil {
		return nil, false, err
	}
	if err := writeNew(certPath, certPEM); err != nil {
		os.Remove(keyPath)
		return nil, false, err
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, false, err
	}
	return &Authority{dir: dir, Cert: cert, certPEM: certPEM}, true, nil
}

// Fingerprint is the SHA-256 of the authority's certificate, which a client's operator can compare with the one in
// its credential.
func (a *Authority) Fingerprint() string { return Fingerprint(a.Cert) }

// Fingerprint is the SHA-256 of a certificate, in hex.
func Fingerprint(c *x509.Certificate) string {
	sum := sha256.Sum256(c.Raw)
	return hex.EncodeToString(sum[:])
}

// Expires is when the authority, and with it every certificate it signed, ends.
func (a *Authority) Expires() time.Time { return a.Cert.NotAfter }

// check refuses a certificate that cannot serve as this authority now.
func (a *Authority) check(now time.Time) error {
	c := a.Cert
	pub, ok := c.PublicKey.(*ecdsa.PublicKey)
	switch {
	case !c.IsCA || !c.BasicConstraintsValid || c.KeyUsage&x509.KeyUsageCertSign == 0:
		return errors.New("not an authority's certificate")
	case !ok || pub.Curve != elliptic.P256():
		return errors.New("not an ECDSA P-256 authority")
	case c.CheckSignatureFrom(c) != nil:
		return errors.New("not a self-signed authority certificate")
	case now.Before(c.NotBefore):
		return fmt.Errorf("the authority is valid only from %s: is this computer's clock right?",
			c.NotBefore.Format(time.RFC3339))
	case !now.Before(c.NotAfter):
		return fmt.Errorf("the authority expired on %s, and with it every credential it issued",
			c.NotAfter.Format(time.DateOnly))
	}
	return nil
}

func (a *Authority) key() (*ecdsa.PrivateKey, error) {
	path := filepath.Join(a.dir, authorityKeyFile)
	data, err := readSmall(path)
	if err != nil {
		return nil, fmt.Errorf("the authority's key cannot be read: %w", err)
	}
	key, err := parseKey(data)
	if err != nil {
		return nil, fmt.Errorf("%s is damaged: %w", path, err)
	}
	if !key.PublicKey.Equal(a.Cert.PublicKey) {
		return nil, fmt.Errorf("%s is not the key of %s", path, authorityCertFile)
	}
	return key, nil
}

// ServerCertificate returns the server's certificate for names, the host names and addresses clients connect with.
// It is made anew when it is missing, damaged, not this authority's, for other names, or near its end.
func (a *Authority) ServerCertificate(names []string, now time.Time) (cert tls.Certificate, renewed bool, err error) {
	certPath, keyPath := filepath.Join(a.dir, serverCertFile), filepath.Join(a.dir, serverKeyFile)
	if certPEM, err := readSmall(certPath); err == nil {
		if keyPEM, err := readSmall(keyPath); err == nil {
			if c, err := keyPair(certPEM, keyPEM); err == nil && a.serves(c.Leaf, names, now) {
				return c, false, nil
			}
		}
	}

	caKey, err := a.key()
	if err != nil {
		return tls.Certificate{}, false, err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, false, err
	}
	serial, err := randomSerial()
	if err != nil {
		return tls.Certificate{}, false, err
	}
	template := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "e-AmuseLink server"},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     earlier(now.Add(serverLifetime), a.Cert.NotAfter),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	for _, n := range names {
		if ip := net.ParseIP(n); ip != nil {
			template.IPAddresses = append(template.IPAddresses, ip)
		} else {
			template.DNSNames = append(template.DNSNames, n)
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, template, a.Cert, &key.PublicKey, caKey)
	if err != nil {
		return tls.Certificate{}, false, err
	}
	keyPEM, err := encodeKey(key)
	if err != nil {
		return tls.Certificate{}, false, err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	// A crash between the two leaves a pair that does not match, which the next start replaces.
	if err := replace(keyPath, keyPEM); err != nil {
		return tls.Certificate{}, false, err
	}
	if err := replace(certPath, certPEM); err != nil {
		return tls.Certificate{}, false, err
	}
	cert, err = keyPair(certPEM, keyPEM)
	return cert, true, err
}

// keyPair is tls.X509KeyPair with Leaf set, which go.mod's language version does not do on its own.
func keyPair(certPEM, keyPEM []byte) (tls.Certificate, error) {
	c, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return c, err
	}
	c.Leaf, err = x509.ParseCertificate(c.Certificate[0])
	return c, err
}

func (a *Authority) serves(c *x509.Certificate, names []string, now time.Time) bool {
	if c == nil || c.CheckSignatureFrom(a.Cert) != nil || c.NotAfter.Sub(now) < serverRenewBefore || now.Before(c.NotBefore) {
		return false
	}
	var have []string
	for _, ip := range c.IPAddresses {
		have = append(have, ip.String())
	}
	have = append(have, c.DNSNames...)
	want := make([]string, 0, len(names))
	for _, n := range names {
		if ip := net.ParseIP(n); ip != nil {
			n = ip.String()
		}
		want = append(want, n)
	}
	slices.Sort(have)
	slices.Sort(want)
	return slices.Equal(have, want)
}

// Issued is a new client credential: a certificate and its key, which only the credential file carries.
type Issued struct {
	Client  Client
	certDER []byte
	keyDER  []byte
}

// IssueClient makes a credential for a client, valid for days from now and never past the authority's own end.
func (a *Authority) IssueClient(name string, days int, now time.Time) (Issued, error) {
	if err := CheckName(name); err != nil {
		return Issued{}, err
	}
	if days < 1 || days > MaxClientDays {
		return Issued{}, fmt.Errorf("a credential lasts 1 to %d days", MaxClientDays)
	}
	caKey, err := a.key()
	if err != nil {
		return Issued{}, err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return Issued{}, err
	}
	id, err := randomHex(8)
	if err != nil {
		return Issued{}, err
	}
	serial, err := randomSerial()
	if err != nil {
		return Issued{}, err
	}
	notAfter := earlier(now.Add(time.Duration(days)*24*time.Hour), a.Cert.NotAfter)
	if notAfter.Sub(now) < 24*time.Hour {
		return Issued{}, fmt.Errorf("the authority ends on %s, too soon to issue a credential; %s",
			a.Cert.NotAfter.Format(time.DateOnly), recoveryHint)
	}
	template := &x509.Certificate{
		SerialNumber: serial,
		// The operator's name for the client stays in clients.json: a certificate is shown to the server only.
		Subject:     pkix.Name{CommonName: "e-AmuseLink client " + id},
		NotBefore:   now.Add(-5 * time.Minute),
		NotAfter:    notAfter,
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, a.Cert, &key.PublicKey, caKey)
	if err != nil {
		return Issued{}, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return Issued{}, err
	}
	sum := sha256.Sum256(der)
	return Issued{
		Client: Client{ID: id, Name: name, Fingerprint: hex.EncodeToString(sum[:]), Issued: now.UTC().Truncate(time.Second),
			Expires: notAfter.UTC().Truncate(time.Second)},
		certDER: der,
		keyDER:  keyDER,
	}, nil
}

// Endpoint describes where clients connect, for the credential file's header. Empty values are left out.
type Endpoint struct {
	Names []string
	Port  int
}

// Credential is the client's credential file: a short description, then the client's certificate, the authority's
// certificate (the one trust anchor for the server) and the client's private key, in that order, as PEM.
func (a *Authority) Credential(is Issued, at Endpoint) []byte {
	var b bytes.Buffer
	b.WriteString("e-AmuseLink remote client credential\n")
	fmt.Fprintf(&b, "Credential: %s\n", is.Client.ID)
	fmt.Fprintf(&b, "Expires: %s\n", is.Client.Expires.Format(time.RFC3339))
	fmt.Fprintf(&b, "Authority: %s (SHA-256 %s)\n", a.Cert.Subject.CommonName, a.Fingerprint())
	if len(at.Names) > 0 {
		fmt.Fprintf(&b, "Server names: %s\n", strings.Join(at.Names, ", "))
	}
	if at.Port != 0 {
		fmt.Fprintf(&b, "Port: %d\n", at.Port)
	}
	b.WriteString("Keep this file private: whoever has it can use the server as this client until it expires or is revoked.\n\n")
	pem.Encode(&b, &pem.Block{Type: "CERTIFICATE", Bytes: is.certDER})
	b.Write(a.certPEM)
	pem.Encode(&b, &pem.Block{Type: "PRIVATE KEY", Bytes: is.keyDER})
	return b.Bytes()
}

// CheckName accepts a client's name: what the operator calls it, 1 to 40 letters, digits, spaces, dots, dashes and
// underscores.
func CheckName(name string) error {
	if len(name) < 1 || len(name) > 40 || strings.TrimSpace(name) != name {
		return errors.New("a client's name is 1 to 40 characters, without spaces at either end")
	}
	for _, r := range name {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune(" ._-", r)) {
			return errors.New("a client's name may hold only letters, digits, spaces, dots, dashes and underscores")
		}
	}
	return nil
}

// WriteCredential writes a credential file that must not exist yet, readable by its owner only (on Unix; on Windows
// the file takes its folder's access).
func WriteCredential(path string, data []byte) error { return writeNew(path, data) }

func earlier(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func randomSerial() (*big.Int, error) {
	return rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
}

func encodeKey(key *ecdsa.PrivateKey) ([]byte, error) {
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), nil
}

func parseCertificate(data []byte) (*x509.Certificate, error) {
	block, _ := pem.Decode(data)
	if block == nil || block.Type != "CERTIFICATE" {
		return nil, errors.New("not a PEM certificate")
	}
	return x509.ParseCertificate(block.Bytes)
}

func parseKey(data []byte) (*ecdsa.PrivateKey, error) {
	block, _ := pem.Decode(data)
	if block == nil || block.Type != "PRIVATE KEY" {
		return nil, errors.New("not a PEM private key")
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	key, ok := k.(*ecdsa.PrivateKey)
	if !ok {
		return nil, errors.New("not an ECDSA key")
	}
	return key, nil
}

// Every file here is small; a larger one is not one of them.
const maxFileBytes = 1 << 20

func readSmall(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxFileBytes {
		return nil, fmt.Errorf("%s is not one of e-AmuseLink's remote files", path)
	}
	return os.ReadFile(path)
}

// writeNew writes a file that must not exist yet, readable and writable by its owner only, and syncs it.
func writeNew(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(path)
	}
	return err
}

// replaceFault, set by tests, fails replace for the path given before anything is written. publishFault fails it
// after the new contents are written in full, just before they replace path.
var replaceFault, publishFault func(path string) error

// replace puts data in place of the file at path: it writes the whole file under a temporary name beside it, syncs
// it, then renames it into place in two steps (see rename). When replace returns nil the new file is on disk. A
// crash, or a failure, can leave the old file with a partial path.tmp (ignored) or a complete path.new; a rename that
// is not atomic can leave only path.new, complete. OpenRegistry recovers from path.new for the credentials list; for
// the server's key and certificate, a pair that does not match is made anew at the next start.
func replace(path string, data []byte) error {
	if replaceFault != nil {
		if err := replaceFault(path); err != nil {
			return err
		}
	}
	// The contents are written in full to path.tmp, which nothing reads, then moved to path.new, then over path. A
	// path.new is never deleted before its contents are in path: OpenRegistry recovers from it, and the contents
	// that replace it always include it (OpenRegistry merges it into the list in memory before anything is saved).
	tmp, next := path+".tmp", path+".new"
	os.Remove(tmp) // one a crash left behind; nothing else writes this name
	if err := writeNew(tmp, data); err != nil {
		return err
	}
	if err := rename(tmp, next); err != nil {
		os.Remove(tmp)
		return err
	}
	if publishFault != nil {
		if err := publishFault(path); err != nil {
			return err
		}
	}
	return rename(next, path)
}
