package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"strconv"
	"strings"
	"time"

	"github.com/orchard-suite/graft/internal/desk"
)

// served is a template's served tool on the handle port (GRF-2012): a
// plain client in the sandbox calls `/serve/<tool>/<path>` as it would
// call the product at `<path>`, under the session's secret or from its
// sandbox's own address, and the gate lends the call the tool's authority
// after it has left the sandbox. Every header that could carry a
// credential is taken out before the gate sets its own; the answer
// streams back as it comes.
func (s *Server) served() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rest := strings.TrimPrefix(r.URL.Path, "/serve/")
		id, at, _ := strings.Cut(rest, "/")
		session, ok := s.servedSession(r)
		if !ok {
			s.log.WarnContext(r.Context(), "served call refused: no session", "tool", id)
			writeError(w, http.StatusUnauthorized, "no agent session is running under this secret or from this address")
			return
		}
		s.serve(w, r, session, id, "/"+at)
	})
}

// servedPath writes a call's path so what the client escaped in it stays
// part of the path: a guest's name in a directory holds a #.
var servedPath = strings.NewReplacer("%", "%25", "?", "%3F", "#", "%23")

// serve makes a session's call of a served tool at a path under it.
func (s *Server) serve(w http.ResponseWriter, r *http.Request, session, id, at string) {
	at = servedPath.Replace(at)
	ctx := r.Context()
	var server bool
	if r.Method == http.MethodPost && s.isServer(ctx, session, id) {
		rpc, ok := s.serverCall(w, r)
		if !ok {
			return
		}
		server, ctx = true, desk.WithRPC(ctx, rpc)
	} else if rpc, ok := rpcCall(r); ok {
		ctx = desk.WithRPC(ctx, rpc)
	}
	method := r.Method
	if r.Header.Get("Upgrade") != "" {
		// A call that turns into a stream both ways, such as kubectl's
		// exec, attach, or port-forward, acts on what it reaches,
		// whatever its method says: it is lent as a change.
		method = http.MethodPost
	}
	waits, err := s.desk.ActWaits(ctx, session, id, method)
	if waits {
		s.hold(w, r.WithContext(ctx), session, id, at)
		return
	}
	var lent *desk.Lent
	if err == nil {
		lent, err = s.desk.Lend(ctx, session, id, method, at, r.URL.RawQuery)
	}
	if errors.Is(err, desk.ErrMachineTool) {
		s.servedMachine(w, r.WithContext(ctx), session, id, at)
		return
	}
	if s.gitRefused(w, r, err) {
		return
	}
	var refused *desk.Refusal
	if rpc, _ := desk.RPCOf(ctx); server && rpc.ID != nil && errors.As(err, &refused) {
		s.log.WarnContext(ctx, "gate call refused", "route", r.URL.Path, "reason", refused.Why)
		writeJSON(w, http.StatusOK, rpc.Refused(refused.Why))
		return
	}
	if !s.lent(w, r, err) {
		return
	}
	r = r.WithContext(ctx)
	if lent.Server && !s.bridged(w, r, lent) {
		return
	}
	var feed *desk.Feed
	if rpc, ok := desk.RPCOf(ctx); ok && rpc.Method == "tools/call" {
		feed = s.desk.CardFeed(ctx, session, id, rpc.Call, rpc.Arguments)
	}
	s.pass(w, r, lent, id, feed)
}

// bridged readies a lent call for an MCP server that takes no handshake,
// and says whether the call goes on: a message the gate answers in the
// server's place is answered here.
func (s *Server) bridged(w http.ResponseWriter, r *http.Request, lent *desk.Lent) bool {
	var raw []byte
	if r.Method == http.MethodPost {
		// serverCall read this body whole and put it back.
		var err error
		if raw, err = io.ReadAll(r.Body); err != nil {
			s.fail(w, r, err)
			return false
		}
		r.Body = io.NopCloser(bytes.NewReader(raw))
	}
	rpc, _ := desk.RPCOf(r.Context())
	did, err := s.desk.Bridge(r.Context(), lent, r.Method, rpc, raw)
	switch {
	case err != nil:
		s.log.WarnContext(r.Context(), "mcp server not asked which way it opens", "tool", lent.Tool, "error", err)
		writeError(w, http.StatusBadGateway, "the product did not answer")
		return false
	case did.Answer != nil:
		writeJSON(w, did.Status, did.Answer)
		return false
	case did.Status != 0:
		w.WriteHeader(did.Status)
		return false
	case did.Body != nil:
		r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(did.Body)), int64(len(did.Body))
	}
	return true
}

// isServer says the session's tool is an MCP server. Where the session
// was not read it says no, and Lend refuses such a tool a message that was
// not read whole.
func (s *Server) isServer(ctx context.Context, session, id string) bool {
	tool, err := s.desk.ServedTool(ctx, session, id)
	return err == nil && tool.MCP
}

// hold holds a served act for its person's Send (GRF-2014) and answers the
// client that it waits: an MCP client as its server would answer the
// tools/call, any other with 202 and the words its agent reads.
func (s *Server) hold(w http.ResponseWriter, r *http.Request, session, id, at string) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, rpcPeek+1))
	if err != nil || len(raw) > rpcPeek {
		writeError(w, http.StatusRequestEntityTooLarge, "an act that waits is shown to its person whole, so its body is at most 1 MB")
		return
	}
	inputs := map[string]any{"method": r.Method, "path": at}
	if r.URL.RawQuery != "" {
		inputs["query"] = r.URL.RawQuery
	}
	tool, err := s.desk.ServedTool(r.Context(), session, id)
	if !s.lent(w, r, err) {
		return
	}
	var rpcID json.RawMessage
	if tool.MCP {
		var one struct {
			ID json.RawMessage `json:"id"`
		}
		if json.Unmarshal(raw, &one) != nil {
			writeError(w, http.StatusBadRequest, "an act that waits is one JSON-RPC tools/call, never a batch")
			return
		}
		rpcID = one.ID
	}
	if len(raw) > 0 {
		var body any
		if json.Unmarshal(raw, &body) != nil {
			writeError(w, http.StatusBadRequest, "an act that waits is shown to its person, so its body is JSON")
			return
		}
		inputs["body"] = body
	}
	text, err := s.desk.HoldServed(r.Context(), session, id, inputs)
	var refused *desk.Refusal
	failed := errors.As(err, &refused)
	if failed {
		text = refused.Why
	} else if !s.lent(w, r, err) {
		return
	}
	if !tool.MCP {
		if failed {
			writeError(w, refused.Status, text)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]string{"state": "waiting", "text": text})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": rpcID, "result": map[string]any{
		"content": []map[string]string{{"type": "text", "text": text}}, "isError": failed,
	}})
}

// serverCall reads the one JSON-RPC message a POST to a tool's MCP server
// carries, and puts in the request's place what the gate read. A body that
// is not one, or is too long to read, is answered here and never sent on.
func (s *Server) serverCall(w http.ResponseWriter, r *http.Request) (desk.RPC, bool) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, mcpBody+1))
	if err != nil || len(raw) > mcpBody {
		writeError(w, http.StatusRequestEntityTooLarge, "the gate reads each message to an MCP server whole, so it is at most 8 MB")
		return desk.RPC{}, false
	}
	rpc, sent, err := desk.ReadRPC(raw)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return desk.RPC{}, false
	}
	r.Body, r.ContentLength, r.TransferEncoding = io.NopCloser(bytes.NewReader(sent)), int64(len(sent)), nil
	r.Header.Set("Content-Type", "application/json")
	r.Header.Del("Content-Encoding")
	rpc.SetHeaders(r.Header)
	return rpc, true
}

// rpcPeek bounds how much of a body the gate reads to find its JSON-RPC
// call; a larger body passes on whole, and names none.
const rpcPeek = 1 << 20

// rpcCall is the JSON-RPC call a POST's body holds, the first of a batch,
// leaving the body whole for the product.
func rpcCall(r *http.Request) (desk.RPC, bool) {
	if r.Method != http.MethodPost || r.Body == nil {
		return desk.RPC{}, false
	}
	head, err := io.ReadAll(io.LimitReader(r.Body, rpcPeek+1))
	r.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(head), r.Body), r.Body}
	if err != nil || len(head) > rpcPeek {
		return desk.RPC{}, false
	}
	type call struct {
		Method string `json:"method"`
		Params struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
			Meta      map[string]any `json:"_meta"`
		} `json:"params"`
	}
	var one call
	if json.Unmarshal(head, &one) != nil {
		var batch []call
		if json.Unmarshal(head, &batch) != nil || len(batch) == 0 {
			return desk.RPC{}, false
		}
		one = batch[0]
		for _, c := range batch {
			if c.Method == "tools/call" {
				one = c
				break
			}
		}
	}
	if one.Method == "" {
		return desk.RPC{}, false
	}
	id, _ := one.Params.Meta[desk.CallKey].(string)
	return desk.RPC{Method: one.Method, Name: one.Params.Name, Call: id, Arguments: one.Params.Arguments}, true
}

// lent answers a call the gate would not lend its authority, and says
// whether it was lent.
func (s *Server) lent(w http.ResponseWriter, r *http.Request, err error) bool {
	var refused *desk.Refusal
	var cloud desk.CloudRefusal
	switch {
	case errors.As(err, &cloud):
		// The Azure command line reads an error only in Resource
		// Manager's shape, and shows nothing of any other.
		s.log.WarnContext(r.Context(), "gate call refused", "route", r.URL.Path, "reason", cloud.Why)
		writeJSON(w, cloud.Status, map[string]any{"error": map[string]string{"code": "GateRefused", "message": cloud.Why}})
	case errors.Is(err, desk.ErrNoHandle):
		writeError(w, http.StatusUnauthorized, "no request is being worked under this session")
	case errors.Is(err, desk.ErrNotServed):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.As(err, &refused):
		s.log.WarnContext(r.Context(), "gate call refused", "route", r.URL.Path, "reason", refused.Why)
		writeError(w, refused.Status, refused.Why)
	case err != nil:
		s.fail(w, r, err)
	default:
		return true
	}
	return false
}

// pass sends a lent call on with its authority in place of every header
// the client sent that could carry a credential, and streams the answer
// back as it comes. what names it in the log.
// A carded call's feed hears each progress its MCP server streams back
// (ORC-0085), and ends with the answer.
func (s *Server) pass(w http.ResponseWriter, r *http.Request, lent *desk.Lent, what string, feed *desk.Feed) {
	start, status := time.Now(), 0
	var failed error
	proxy := &httputil.ReverseProxy{
		FlushInterval: -1,
		Transport:     lent.Transport,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL = lent.Target
			pr.Out.Host = lent.Target.Host
			for _, h := range []string{"Authorization", "X-Api-Key", "Cookie", "Proxy-Authorization", "Private-Token", "Job-Token", "X-Http-Method-Override"} {
				pr.Out.Header.Del(h)
			}
			if lent.Answer != nil {
				// The gate reads this answer, so the transport asks for
				// an encoding it undoes itself.
				pr.Out.Header.Del("Accept-Encoding")
			}
			for k, v := range lent.Header {
				pr.Out.Header[k] = v
			}
		},
		ModifyResponse: func(resp *http.Response) error {
			// A product's cookie is the person's, and stays at the gate.
			resp.Header.Del("Set-Cookie")
			status = resp.StatusCode
			if lent.Answer != nil {
				if err := lent.Answer(resp); err != nil {
					return err
				}
			}
			if feed != nil {
				if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
					resp.Body = desk.MCPProgress(resp.Body, feed)
				} else {
					feed.Close()
				}
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			failed = err
			feed.Close()
			writeError(w, http.StatusBadGateway, "the product did not answer")
		},
	}
	proxy.ServeHTTP(w, r)
	desk.LogCall(r.Context(), s.log, what, r.Method, status, time.Since(start), failed)
}

// bearerOf is the bearer token a call carries, or empty.
func bearerOf(r *http.Request) string {
	token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return token
}

// servedSession is the agent session a served call comes from: the one
// its secret names, or the one bound to its sandbox's address.
func (s *Server) servedSession(r *http.Request) (string, bool) {
	secret := bearerOf(r)
	if secret == "" {
		secret = r.Header.Get("X-Api-Key")
	}
	if secret == "" {
		// glab's, for the forge's API.
		secret = r.Header.Get("Private-Token")
	}
	// The Azure command line sends the stand-in the gate's identity
	// answered, which carries the session's secret.
	secret = desk.SecretOfStandIn(secret)
	owner, err := s.desk.Session(r.Context(), secret)
	if errors.Is(err, desk.ErrNoHandle) {
		if host, _, splitErr := net.SplitHostPort(r.RemoteAddr); splitErr == nil {
			owner, err = s.desk.SessionAt(r.Context(), host)
		}
	}
	if err != nil && !errors.Is(err, desk.ErrNoHandle) {
		s.log.ErrorContext(r.Context(), "session not read", "error", err)
	}
	return owner, err == nil
}

// forgeDoor is the forge on the handle port: git in the sandbox calls
// `/forge/<repository>.git/...`, or the same without `.git` as the forge
// also answers, as it would call the forge, under the
// session's secret or from its bound address, and the gate adds the
// forge's token for that repository to a call it lends. A call it does
// not lend is answered as git's own error, so git shows the reason.
func (s *Server) forgeDoor() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		repo, at, reads := forgeCall(strings.TrimPrefix(r.URL.Path, "/forge/"))
		session, ok := s.servedSession(r)
		if !ok {
			s.log.WarnContext(r.Context(), "forge read refused: no session", "repository", repo)
			writeError(w, http.StatusUnauthorized, "no agent session is running under this secret or from this address")
			return
		}
		if !reads {
			writeError(w, http.StatusNotFound, "the forge door reads /forge/<repository>.git/ and git's calls under it")
			return
		}
		lent, err := s.desk.Forge(r.Context(), session, repo, r.Method, "/"+at, r.URL.RawQuery)
		if s.gitRefused(w, r, err) || !s.lent(w, r, err) {
			return
		}
		s.pass(w, r, lent, "forge", nil)
	})
}

// forgeBody is the most a change to the forge may hold.
const forgeBody = 4 << 20

// forgeAPI is the forge's API on the handle port, as its own command line
// calls it: with the session's secret where its token goes, which the gate
// takes out before it adds the person's.
func (s *Server) forgeAPI(w http.ResponseWriter, r *http.Request) {
	session, ok := s.servedSession(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "no agent session is running under this secret or from this address")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		body, err := io.ReadAll(io.LimitReader(r.Body, forgeBody+1))
		if err != nil || len(body) > forgeBody {
			writeError(w, http.StatusRequestEntityTooLarge, "the gate reads a change to the forge whole, up to 4 MB")
			return
		}
		if err := desk.ForgeWords(r.Header.Get("Content-Type"), body, r.URL.RawQuery); err != nil {
			s.lent(w, r, err)
			return
		}
		r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
	}
	lent, err := s.desk.ForgeAPI(r.Context(), session, r.Method, strings.TrimPrefix(r.URL.EscapedPath(), desk.ForgeAPIPath), r.URL.RawQuery)
	if !s.lent(w, r, err) {
		return
	}
	s.pass(w, r, lent, "forge", nil)
}

// gitCalls are the calls git's smart HTTP makes under a repository's
// address.
var gitCalls = []string{"/info/refs", "/git-upload-pack", "/git-receive-pack"}

// forgeCall reads the repository and git's call from a path under the
// door. A repository's address ends in `.git`, or not, as the forge takes
// either: `git clone https://github.com/acme/api` works on a laptop.
func forgeCall(p string) (repo, at string, ok bool) {
	if repo, at, ok := strings.Cut(p, ".git/"); ok {
		return repo, at, repo != ""
	}
	for _, call := range gitCalls {
		if repo, ok := strings.CutSuffix(p, call); ok && repo != "" {
			return repo, call[1:], true
		}
	}
	return "", "", false
}

// gitRefused answers a git client's first call that the gate refuses as
// its service would, with the reason as git's ERR line, which git prints
// as the remote's error. It says whether it answered.
func (s *Server) gitRefused(w http.ResponseWriter, r *http.Request, err error) bool {
	var refused *desk.Refusal
	service := r.URL.Query().Get("service")
	if !errors.As(err, &refused) || r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, gitCalls[0]) || (service != "git-upload-pack" && service != "git-receive-pack") {
		return false
	}
	s.log.WarnContext(r.Context(), "git call refused", "route", r.URL.Path, "reason", refused.Why)
	w.Header().Set("Content-Type", "application/x-"+service+"-advertisement")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = io.WriteString(w, pktLine("# service="+service+"\n")+"0000"+pktLine("ERR "+refused.Why))
	return true
}

// pktLine is one line of git's packet format: its length, then itself.
func pktLine(s string) string { return fmt.Sprintf("%04x%s", len(s)+4, s) }

// signDoor signs a conversation's landing proof: the body is the data its
// engine's agent was asked to sign, flags the agent's flags, and the
// answer the signature in SSH's wire form.
func (s *Server) signDoor(w http.ResponseWriter, r *http.Request) {
	session, ok := s.servedSession(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "no agent session is running under this secret or from this address")
		return
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	if err != nil {
		writeError(w, http.StatusBadRequest, "the data to sign was not read")
		return
	}
	flags, _ := strconv.ParseUint(r.URL.Query().Get("flags"), 10, 32)
	sig, err := s.desk.Sign(r.Context(), session, data, uint32(flags))
	if !s.lent(w, r, err) {
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	_, _ = w.Write(sig)
}

// identity answers a managed identity's token request, as App Service's
// endpoint does: the session's secret in X-IDENTITY-HEADER, the resource in
// the query, with the client id where the client names one, which is how it
// names another tenant, and the gate's stand-in in the answer. The person's pass
// never leaves the gate.
func (s *Server) identity(w http.ResponseWriter, r *http.Request) {
	secret := r.Header.Get("X-Identity-Header")
	if _, err := s.desk.Session(r.Context(), secret); errors.Is(err, desk.ErrNoHandle) {
		s.lent(w, r, err)
		return
	}
	resource := r.URL.Query().Get("resource")
	if resource == "" {
		writeError(w, http.StatusBadRequest, "a token request names its resource")
		return
	}
	token, err := s.desk.Identity(r.Context(), secret, resource, r.URL.Query().Get("client_id"))
	if !s.lent(w, r, err) {
		return
	}
	writeJSON(w, http.StatusOK, token)
}
