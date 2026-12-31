package web

import (
	"bufio"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/orchard-suite/graft/internal/desk"
	kittelemetry "github.com/orchard-suite/platformkit/v3/telemetry"
)

// carried is the handle port as the way to a served cloud's hosts
// (GRF-2009 point 3): az in a sandbox asks it to CONNECT to the host it
// calls, and the gate answers as that host, under the host's certificate,
// which the sandbox trusts. It reads each call inside, and lends it to the
// session's tool for that host as any served call. A host no tool serves
// is refused: nothing passes through unread, and nothing is carried on.
func (s *Server) carried(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			next.ServeHTTP(w, r)
			return
		}
		host, port, err := net.SplitHostPort(r.Host)
		cert := s.desk.HostTLS(host)
		if err != nil || port != "443" || cert == nil {
			writeError(w, http.StatusForbidden, "the gate carries calls only to a host a tool serves")
			return
		}
		conn, buf, err := http.NewResponseController(w).Hijack()
		if err != nil {
			s.fail(w, r, err)
			return
		}
		_ = conn.SetDeadline(time.Time{})
		if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
			conn.Close()
			return
		}
		inner := tls.Server(&peeked{Conn: conn, r: bufferedBy(conn, buf)}, &tls.Config{Certificates: []tls.Certificate{*cert}, MinVersion: tls.VersionTLS12, NextProtos: []string{"http/1.1"}})
		srv := &http.Server{Handler: kittelemetry.Handler(s.logged(s.cloudCall(host)), "handle"), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}
		// Serve returns once it has the one connection, which answers on
		// by itself until either side closes it.
		_ = srv.Serve(&oneConn{conn: inner})
	})
}

// cloudCall lends a call the gate read as host to the session's tool that
// serves it.
func (s *Server) cloudCall(host string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		session, ok := s.servedSession(r)
		if !ok {
			s.lent(w, r, desk.CloudRefusal{Refusal: &desk.Refusal{Status: http.StatusUnauthorized, Why: "no agent session is running under this secret or from this address"}})
			return
		}
		id, err := s.desk.CloudTool(r.Context(), session, host, desk.TenantOfStandIn(bearerOf(r)))
		if s.lent(w, r, err) {
			s.serve(w, r, session, id, r.URL.Path)
		}
	})
}

// bufferedBy is what reads conn on: the server's own reader where it read
// ahead, else conn itself.
func bufferedBy(conn net.Conn, buf *bufio.ReadWriter) *bufio.Reader {
	if buf.Reader.Buffered() > 0 {
		return buf.Reader
	}
	return bufio.NewReader(conn)
}

// oneConn is a listener that holds one connection.
type oneConn struct{ conn net.Conn }

func (l *oneConn) Accept() (net.Conn, error) {
	if l.conn == nil {
		return nil, io.EOF
	}
	c := l.conn
	l.conn = nil
	return c, nil
}

func (l *oneConn) Close() error   { return nil }
func (l *oneConn) Addr() net.Addr { return &net.TCPAddr{} }
