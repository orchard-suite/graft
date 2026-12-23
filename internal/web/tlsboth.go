package web

import (
	"bufio"
	"crypto/tls"
	"net"
	"time"
)

// EitherTLS is l answering TLS and plain HTTP on the one port: a
// connection whose first byte opens a TLS handshake is served cert, and
// any other is served plain. The handle port answers both, so a client
// that sends a credential only over TLS, such as the Azure command line,
// reaches the gate at the address every other client does.
func EitherTLS(l net.Listener, cert *tls.Certificate) net.Listener {
	return &eitherTLS{Listener: l, config: &tls.Config{Certificates: []tls.Certificate{*cert}, MinVersion: tls.VersionTLS12}}
}

type eitherTLS struct {
	net.Listener
	config *tls.Config
}

// tlsHandshake is the first byte of a TLS record that opens a handshake.
const tlsHandshake = 0x16

// sniffWait bounds how long a connection may wait before its first byte.
const sniffWait = 10 * time.Second

func (e *eitherTLS) Accept() (net.Conn, error) {
	c, err := e.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &sniffed{Conn: c, config: e.config}, nil
}

// sniffed is a connection that learns on its first read whether it is
// TLS, so Accept never waits on a slow client.
type sniffed struct {
	net.Conn
	config *tls.Config
	inner  net.Conn
	err    error
}

func (s *sniffed) open() {
	if s.inner != nil || s.err != nil {
		return
	}
	_ = s.Conn.SetReadDeadline(time.Now().Add(sniffWait))
	r := bufio.NewReader(s.Conn)
	first, err := r.Peek(1)
	_ = s.Conn.SetReadDeadline(time.Time{})
	if err != nil {
		s.err = err
		return
	}
	plain := &peeked{Conn: s.Conn, r: r}
	if first[0] == tlsHandshake {
		s.inner = tls.Server(plain, s.config)
		return
	}
	s.inner = plain
}

func (s *sniffed) Read(b []byte) (int, error) {
	s.open()
	if s.err != nil {
		return 0, s.err
	}
	return s.inner.Read(b)
}

func (s *sniffed) Write(b []byte) (int, error) {
	s.open()
	if s.err != nil {
		return 0, s.err
	}
	return s.inner.Write(b)
}

func (s *sniffed) Close() error {
	if s.inner != nil {
		return s.inner.Close()
	}
	return s.Conn.Close()
}

// peeked is a connection whose first bytes were read ahead into r.
type peeked struct {
	net.Conn
	r *bufio.Reader
}

func (p *peeked) Read(b []byte) (int, error) { return p.r.Read(b) }
