package desk

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/url"
	"strings"
	"time"

	"github.com/orchard-suite/graft/internal/seal"
)

// The handle port answers TLS too, on the same port, for a client that
// sends a credential only over TLS, such as the Azure command line
// (GRF-2009 point 3). Its certificate is the gate's own, for the handle's
// host: a sandbox trusts it alone, beside the system's roots, and it
// signs nothing else. Graft makes it once and keeps its key sealed, so
// every copy answers with the same one and a sandbox outlives a release.
//
// Each host the shelf serves the Azure command line has a certificate of
// its own too, made and kept the same way: the gate ends the TLS of a call
// carried to it for that host, so it reads the call before it lends it the
// person's pass. One host's certificate is never made again for another's
// sake, so a tool added to the shelf breaks no sandbox that is open.

// handleTLSKey is the name the handle's certificate is kept under.
const handleTLSKey = "handle-tls"

// hostTLSKey is the name a served host's certificate is kept under.
func hostTLSKey(host string) string { return "host-tls/" + host }

// handleTLSLife is how long a handle certificate lasts. A sandbox holds
// it as it opened, so it is made long, and made again only for a new host.
const handleTLSLife = 10 * 365 * 24 * time.Hour

// HandleTLS is the handle port's certificate: as the listener serves it,
// and as a sandbox trusts it.
type HandleTLS struct {
	Certificate tls.Certificate
	// PEM is the certificate alone, which a sandbox trusts.
	PEM string
}

// ErrNoSeal is a key the gate would keep with no seal to keep it under.
var ErrNoSeal = errors.New("this Graft seals nothing (GRAFT_SEAL), so the handle port answers no TLS")

// HandleTLS reads the handle port's certificate, making it the first time
// or when the handle's host changed, and each served host's beside it, and
// holds them for servedOn and HostTLS.
func (d *Desk) HandleTLS(ctx context.Context) (*HandleTLS, error) {
	if d.sealer == nil {
		return nil, ErrNoSeal
	}
	host, err := handleHost(d.cfg.HandleURL)
	if err != nil {
		return nil, err
	}
	h, err := d.keptTLS(ctx, handleTLSKey, host)
	if err != nil {
		return nil, err
	}
	hosts := map[string]*HandleTLS{}
	for _, served := range d.prog.CloudHosts() {
		if hosts[served], err = d.keptTLS(ctx, hostTLSKey(served), served); err != nil {
			return nil, err
		}
	}
	d.mu.Lock()
	d.handleTLS, d.hostTLS = h, hosts
	d.mu.Unlock()
	return h, nil
}

// HostTLS is the certificate the gate answers a served host's calls with,
// or nil where the shelf serves the Azure command line no such host.
func (d *Desk) HostTLS(host string) *tls.Certificate {
	d.mu.Lock()
	defer d.mu.Unlock()
	if h := d.hostTLS[strings.ToLower(host)]; h != nil {
		return &h.Certificate
	}
	return nil
}

// keptTLS reads the certificate for host kept under name, making it the
// first time or when what is kept is another host's.
func (d *Desk) keptTLS(ctx context.Context, name, host string) (*HandleTLS, error) {
	kept, err := d.store.GateKey(ctx, name)
	if err != nil {
		return nil, err
	}
	var h *HandleTLS
	if kept != nil {
		h, err = openHandleTLS(ctx, d.sealer, *kept)
		if errors.Is(err, seal.ErrOtherKey) {
			h, err = nil, nil
		}
		if err != nil {
			return nil, err
		}
	}
	if h == nil || !covers(h.Certificate.Leaf, host) {
		made, err := makeHandleTLS(host, d.now())
		if err != nil {
			return nil, err
		}
		sealed, err := sealHandleTLS(ctx, d.sealer, made)
		if err != nil {
			return nil, err
		}
		if kept == nil {
			// Two copies that start at once keep the first one's.
			got, err := d.store.AddGateKey(ctx, name, sealed)
			if err != nil {
				return nil, err
			}
			if h, err = openHandleTLS(ctx, d.sealer, got); err != nil {
				return nil, err
			}
		} else {
			if err := d.store.PutGateKey(ctx, name, sealed); err != nil {
				return nil, err
			}
			h = made
		}
	}
	return h, nil
}

// handleCA is what a sandbox that calls hosts through the gate trusts: the
// handle's certificate and each host's own. Empty where the handle answers
// no TLS.
func (d *Desk) handleCA(hosts ...string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.handleTLS == nil {
		return ""
	}
	out := d.handleTLS.PEM
	for _, host := range hosts {
		if h := d.hostTLS[host]; h != nil {
			out += h.PEM
		}
	}
	return out
}

// handleHost is the host a sandbox reaches the handle port at.
func handleHost(handle string) (string, error) {
	u, err := url.Parse(handle)
	if err != nil || u.Hostname() == "" {
		return "", errors.New("GRAFT_HANDLE_URL names no host")
	}
	return u.Hostname(), nil
}

// HandleTLSURL is the handle port's address over TLS: the same host and
// port, which answers both.
func HandleTLSURL(handle string) string {
	return "https://" + strings.TrimPrefix(strings.TrimPrefix(strings.TrimRight(handle, "/"), "http://"), "https://")
}

func covers(cert *x509.Certificate, host string) bool {
	return cert != nil && cert.VerifyHostname(host) == nil
}

// makeHandleTLS makes a certificate for host that is its own authority,
// so a sandbox trusts it and nothing it might sign.
func makeHandleTLS(host string, now time.Time) (*HandleTLS, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: host, Organization: []string{"Graft's gate"}},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(handleTLSLife),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLenZero:        true,
	}
	if ip := net.ParseIP(host); ip != nil {
		tmpl.IPAddresses = []net.IP{ip}
	} else {
		tmpl.DNSNames = []string{host}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	return handleTLSOf(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}))
}

func handleTLSOf(certPEM, keyPEM []byte) (*HandleTLS, error) {
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, err
	}
	if pair.Leaf == nil {
		if pair.Leaf, err = x509.ParseCertificate(pair.Certificate[0]); err != nil {
			return nil, err
		}
	}
	return &HandleTLS{Certificate: pair, PEM: string(certPEM)}, nil
}

// sealedTLS is a certificate of the gate's as it is sealed.
type sealedTLS struct {
	Cert string `json:"cert"`
	Key  string `json:"key"`
}

func sealHandleTLS(ctx context.Context, w seal.Wrapper, h *HandleTLS) (seal.Sealed, error) {
	keyDER, err := x509.MarshalPKCS8PrivateKey(h.Certificate.PrivateKey)
	if err != nil {
		return seal.Sealed{}, err
	}
	raw, err := json.Marshal(sealedTLS{Cert: h.PEM, Key: string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}))})
	if err != nil {
		return seal.Sealed{}, err
	}
	return seal.Seal(ctx, w, raw)
}

func openHandleTLS(ctx context.Context, w seal.Wrapper, s seal.Sealed) (*HandleTLS, error) {
	raw, err := seal.Open(ctx, w, s)
	if err != nil {
		return nil, err
	}
	var k sealedTLS
	if err := json.Unmarshal(raw, &k); err != nil {
		return nil, err
	}
	return handleTLSOf([]byte(k.Cert), []byte(k.Key))
}
