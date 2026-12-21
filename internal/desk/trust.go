package desk

import (
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"sync"

	"github.com/orchard-suite/graft/internal/program"
)

// A product that no public authority signs, such as a cluster's own API
// server, names the authority that does in its tool's ca: the gate trusts
// it for that tool's calls alone, and every other call trusts the system's
// roots as before.

// trusts are the transports that trust a tool's own authority, by its PEM.
var trusts sync.Map

// transportFor is the transport a call of tool goes by: nil, the default,
// where the tool names no authority of its own. The PEM was read when the
// template loaded, so it holds a certificate.
func transportFor(tool *program.TemplateTool) http.RoundTripper {
	if tool.CA == "" {
		return nil
	}
	if t, ok := trusts.Load(tool.CA); ok {
		return t.(*http.Transport)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM([]byte(tool.CA))
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	got, _ := trusts.LoadOrStore(tool.CA, t)
	return got.(*http.Transport)
}

// clientFor is the client the gate calls tool's product with: its own
// products client, trusting the tool's authority where it names one.
func (d *Desk) clientFor(rt http.RoundTripper) *http.Client {
	if rt == nil {
		return d.products
	}
	c := *d.products
	c.Transport = rt
	return &c
}
