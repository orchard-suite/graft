package desk

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"golang.org/x/net/html"

	"github.com/orchard-suite/graft/internal/annals"
	"github.com/orchard-suite/graft/internal/program"
	kit "github.com/orchard-suite/platformkit/v3/annals"
)

// A tool that reads the public web (program.AsPublic) is fetched by the
// gate itself, never from the sandbox (GRF-2015). The fetch carries no
// credential, goes by GET alone, reaches only a public address, and only
// at an address the conversation already holds from outside its agent:
// one its person's words named, one the model's web search found, or a
// link on a page the gate fetched for it. An address the agent wrote
// itself, such as one with a secret in its query, is never fetched, so
// the tool reads and never sends.

// FetchCall is the one tool of a public tool's MCP server.
const FetchCall = "fetch"

// FetchSchema is the arguments of a public tool's fetch.
var FetchSchema = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"url":    map[string]any{"type": "string", "description": "The page's address, exactly as the conversation holds it"},
		"offset": map[string]any{"type": "integer", "description": "Where in the page's text to start, from the last answer's next offset; 0 when left out"},
	},
	"required": []string{"url"},
}

// FetchBrief is what the agent reads of a public tool's fetch.
func FetchBrief(tool *program.TemplateTool) string {
	return strings.TrimSpace(tool.Description + "\n\nFetches one public web page as text, its links written [text](address). It fetches only an address the conversation holds already: one the person wrote, one a web search found, or a link on a page this tool fetched. Search the web first for any other page.")
}

const (
	// ledgerSize is the most addresses one conversation holds; past it,
	// the oldest are forgotten.
	ledgerSize = 20000
	// maxPage is the most of one page the gate reads.
	maxPage = 8 << 20
	// pageChunk is the most of a page's text one answer hands back.
	pageChunk = 100_000
	// maxHops is the most redirects one fetch follows.
	maxHops = 5
)

// ledger is the addresses one conversation holds, oldest first.
type ledger struct {
	mu    sync.Mutex
	seen  map[string]bool
	order []string
}

func (l *ledger) add(raw string) {
	key, ok := addressKey(raw)
	if !ok {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.seen == nil {
		l.seen = map[string]bool{}
	}
	if l.seen[key] {
		return
	}
	l.seen[key] = true
	l.order = append(l.order, key)
	if len(l.order) > ledgerSize {
		delete(l.seen, l.order[0])
		l.order = l.order[1:]
	}
}

func (l *ledger) holds(raw string) bool {
	key, ok := addressKey(raw)
	if !ok {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.seen[key]
}

// addressKey is an address as the ledger keeps it: its host in lower
// case, its path and query as written, with no scheme, fragment, or
// default port, so the same page by http and by https is one.
func addressKey(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return "", false
	}
	host := strings.ToLower(u.Hostname())
	if p := u.Port(); p != "" && p != "80" && p != "443" {
		host += ":" + p
	}
	path := u.EscapedPath()
	if path == "" {
		path = "/"
	}
	key := host + path
	if u.RawQuery != "" {
		key += "?" + u.RawQuery
	}
	return key, true
}

// addresses are the web addresses in text, as a person writes them.
func addresses(text string) []string {
	var out []string
	for _, f := range strings.FieldsFunc(text, func(r rune) bool {
		return r <= ' ' || strings.ContainsRune("<>\"'`()[]{}|\\^", r)
	}) {
		i := strings.Index(f, "http://")
		if j := strings.Index(f, "https://"); i < 0 || (j >= 0 && j < i) {
			i = j
		}
		if i < 0 {
			continue
		}
		a := strings.TrimRight(f[i:], ".,;:!?*_")
		if _, ok := addressKey(a); ok {
			out = append(out, a)
		}
	}
	return out
}

// conversationLedger is the ledger of the conversation session names,
// while its sandbox lives; nil for none.
func (d *Desk) conversationLedger(session string) (*hosted, *ledger) {
	conversation, ok := strings.CutPrefix(session, hostedSession)
	if !ok {
		return nil, nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	h := d.hosted[conversation]
	if h == nil || h.over {
		return nil, nil
	}
	if h.seen == nil {
		h.seen = &ledger{}
	}
	return h, h.seen
}

// Found keeps the addresses a web search the model ran found for the
// session's conversation: the provider's answer, not the agent's words.
func (d *Desk) Found(session string, urls []string) {
	if _, l := d.conversationLedger(session); l != nil {
		for _, u := range urls {
			l.add(u)
		}
	}
}

// FetchPublic fetches one public page for the session's conversation by
// its public tool id, and answers its text from offset.
func (d *Desk) FetchPublic(ctx context.Context, session, id, address string, offset int) (ServedAnswer, error) {
	h, l := d.conversationLedger(session)
	if h == nil {
		return ServedAnswer{}, ErrNoHandle
	}
	d.mu.Lock()
	t, person := h.template, h.person
	d.mu.Unlock()
	var tool *program.TemplateTool
	if t != nil && h.box != nil {
		tool = t.Tool(id)
	}
	if tool == nil || tool.Serve == nil || tool.Authority != program.AsPublic {
		return ServedAnswer{}, fmt.Errorf("%w: %s", ErrNotServed, id)
	}
	u, err := url.Parse(strings.TrimSpace(address))
	step := annals.Step{Verb: "conversation.tool_called", Items: []kit.Item{{System: "graft", Kind: "tool", ID: t.Name + "/" + id, Access: tool.Authority}},
		Labels: map[string]string{"tool": id, "template": t.Key(), "authority": tool.Authority, "agent": t.Name, "conversation": h.id, "served": "true"}}
	refuse := func(why string) (ServedAnswer, error) {
		step.Outcome, step.Reason = annals.Refused, why
		d.annals.PostLive(ctx, session, person, d.liveStep(), step)
		return ServedAnswer{Text: why, Error: true}, nil
	}
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return refuse("url is a page's whole address, from http:// or https://")
	}
	step.Labels["host"] = strings.ToLower(u.Hostname())
	if !l.holds(address) {
		return refuse("This conversation does not hold that address: fetch reads only an address the person wrote, a web search found, or a page fetched here links to, exactly as written. Search the web for the page first.")
	}
	if offset < 0 {
		offset = 0
	}
	page, final, err := d.fetchPage(ctx, u)
	if final != nil {
		l.add(final.String())
	}
	if err != nil {
		step.Outcome, step.Reason = annals.Failed, "the page could not be read"
		d.annals.PostLive(ctx, session, person, d.liveStep(), step)
		return ServedAnswer{Text: "The page could not be read: " + err.Error(), Error: true}, nil
	}
	for _, link := range page.links {
		l.add(link)
	}
	d.annals.PostLive(ctx, session, person, d.liveStep(), step)
	return ServedAnswer{Text: page.chunk(final, offset)}, nil
}

// page is a fetched page as the agent reads it.
type page struct {
	status int
	title  string
	text   string
	links  []string
}

// chunk is the page's text from offset, cut to one answer, with where
// the next starts.
func (p page) chunk(final *url.URL, offset int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n%d %s\n", final, p.status, http.StatusText(p.status))
	if p.title != "" {
		fmt.Fprintf(&b, "Title: %s\n", p.title)
	}
	b.WriteString("\n")
	if offset >= len(p.text) {
		b.WriteString("(nothing past that offset)")
		return b.String()
	}
	text := p.text[offset:]
	if len(text) > pageChunk {
		cut := pageChunk
		for cut > 0 && !utf8.RuneStart(text[cut]) {
			cut--
		}
		text = text[:cut]
		fmt.Fprintf(&b, "%s\n\n(the page goes on: call again with offset %d)", text, offset+cut)
		return b.String()
	}
	b.WriteString(text)
	return b.String()
}

// errNotPublic is an address that is no public host on the web's ports.
var errNotPublic = errors.New("that address is not a public host on port 80 or 443")

// publicTo is publicAddr, refusing the estate's own ranges too.
func publicTo(own []netip.Prefix) func(netip.Addr, int) bool {
	return func(ip netip.Addr, port int) bool {
		for _, p := range own {
			if p.Contains(ip.Unmap()) {
				return false
			}
		}
		return publicAddr(ip, port)
	}
}

// publicAddr says whether ip:port is a public host on the web's ports.
func publicAddr(ip netip.Addr, port int) bool {
	ip = ip.Unmap()
	if port != 80 && port != 443 {
		return false
	}
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	for _, p := range notPublic {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

// notPublic are ranges no public host answers on that the checks above
// do not name: shared address space, which a cluster may give its pods,
// and the ranges kept for tests, benchmarks, and translation.
var notPublic = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"),
}

// publicWeb is the client the gate fetches the public web with: no
// proxy, no cookies, and a dial that refuses each address allow does
// not take, checked on the address it dials after every lookup and
// every redirect.
func publicWeb(allow func(netip.Addr, int) bool) *http.Client {
	dialer := &net.Dialer{Timeout: 10 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(address)
		if err != nil || !allow(ap.Addr(), int(ap.Port())) {
			return errNotPublic
		}
		return nil
	}}
	return &http.Client{
		Timeout: 30 * time.Second,
		Transport: &http.Transport{
			Proxy:                 nil,
			DialContext:           dialer.DialContext,
			ForceAttemptHTTP2:     true,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: 20 * time.Second,
			MaxIdleConns:          32,
			IdleConnTimeout:       90 * time.Second,
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxHops {
				return fmt.Errorf("it redirects more than %d times", maxHops)
			}
			if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
				return errors.New("it redirects off the web")
			}
			return nil
		},
	}
}

// fetchPage reads one page by GET, and answers it with the address it
// ended at.
func (d *Desk) fetchPage(ctx context.Context, u *url.URL) (page, *url.URL, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return page{}, nil, err
	}
	req.Header.Set("User-Agent", "Graft (an agent's web fetch)")
	req.Header.Set("Accept", "text/html, text/plain, text/markdown, application/json, application/xml;q=0.9, */*;q=0.5")
	resp, err := d.web.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		if errors.Is(err, errNotPublic) {
			return page{}, nil, errNotPublic
		}
		return page{}, nil, errors.New(firstLine(err.Error()))
	}
	defer resp.Body.Close()
	final := resp.Request.URL
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxPage+1))
	if err != nil {
		return page{}, final, errors.New("its answer broke off")
	}
	if len(raw) > maxPage {
		raw = raw[:maxPage]
	}
	p := page{status: resp.StatusCode}
	kind, params, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	switch {
	case kind == "text/html" || kind == "application/xhtml+xml" || (kind == "" && looksHTML(raw)):
		p.title, p.text, p.links = readHTML(raw, final)
	case strings.HasPrefix(kind, "text/") || kind == "application/json" || kind == "application/xml" || strings.HasSuffix(kind, "+json") || strings.HasSuffix(kind, "+xml"):
		if cs := strings.ToLower(params["charset"]); cs != "" && cs != "utf-8" && cs != "us-ascii" {
			return page{}, final, fmt.Errorf("it is written in %s, which this tool does not read", cs)
		}
		p.text = strings.ToValidUTF8(string(raw), "�")
		p.links = addresses(p.text)
	default:
		return page{}, final, fmt.Errorf("it is %s, which this tool does not read as text", valueOr(kind, "of no type").(string))
	}
	return p, final, nil
}

func looksHTML(raw []byte) bool {
	head := strings.ToLower(string(raw[:min(len(raw), 512)]))
	return strings.Contains(head, "<html") || strings.Contains(head, "<!doctype html")
}

// skipped are elements whose text a reader never sees.
var skipped = map[string]bool{"script": true, "style": true, "noscript": true, "template": true, "svg": true, "iframe": true, "head": true, "canvas": true}

// blocks are elements that start a new line.
var blocks = map[string]bool{"p": true, "div": true, "section": true, "article": true, "main": true, "header": true, "footer": true, "nav": true, "aside": true,
	"h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true, "ul": true, "ol": true, "li": true, "table": true, "tr": true, "pre": true,
	"blockquote": true, "br": true, "hr": true, "dl": true, "dt": true, "dd": true, "figure": true, "figcaption": true, "form": true}

// readHTML is a page's title, its text with its links written
// [text](address) against base, and every address it links to.
func readHTML(raw []byte, base *url.URL) (title, text string, links []string) {
	z := html.NewTokenizer(strings.NewReader(string(raw)))
	var b strings.Builder
	skip, pre := 0, 0
	inTitle := false
	var href string
	var anchor strings.Builder
	write := func(s string) {
		if href != "" {
			anchor.WriteString(s)
		} else {
			b.WriteString(s)
		}
	}
	newline := func() {
		if href != "" {
			return
		}
		s := b.String()
		if len(s) > 0 && !strings.HasSuffix(s, "\n") {
			b.WriteString("\n")
		}
	}
	for {
		tt := z.Next()
		switch tt {
		case html.ErrorToken:
			return strings.TrimSpace(title), tidy(b.String()), links
		case html.StartTagToken, html.SelfClosingTagToken:
			closed := tt == html.SelfClosingTagToken
			name, hasAttr := z.TagName()
			tag := string(name)
			if tag == "title" && !closed {
				inTitle = true
			}
			if skipped[tag] {
				if !closed {
					skip++
				}
				continue
			}
			if skip > 0 {
				continue
			}
			if blocks[tag] {
				newline()
			}
			switch {
			case tag == "pre":
				pre++
			case strings.HasPrefix(tag, "h") && len(tag) == 2 && tag[1] >= '1' && tag[1] <= '6':
				write(strings.Repeat("#", int(tag[1]-'0')) + " ")
			case tag == "li":
				write("- ")
			case tag == "a" && hasAttr:
				for {
					k, v, more := z.TagAttr()
					if string(k) == "href" {
						if to, err := base.Parse(strings.TrimSpace(string(v))); err == nil && (to.Scheme == "http" || to.Scheme == "https") {
							to.Fragment = ""
							href = to.String()
							anchor.Reset()
						}
					}
					if !more {
						break
					}
				}
			}
		case html.EndTagToken:
			name, _ := z.TagName()
			tag := string(name)
			if tag == "title" {
				inTitle = false
			}
			if skipped[tag] {
				if skip > 0 {
					skip--
				}
				continue
			}
			if skip > 0 {
				continue
			}
			if tag == "a" && href != "" {
				words := strings.Join(strings.Fields(anchor.String()), " ")
				to := href
				href = ""
				links = append(links, to)
				if words == "" {
					words = to
				}
				b.WriteString("[" + words + "](" + to + ")")
				continue
			}
			if tag == "pre" && pre > 0 {
				pre--
			}
			if blocks[tag] {
				newline()
			}
		case html.TextToken:
			if inTitle {
				title += string(z.Text())
				continue
			}
			if skip > 0 {
				continue
			}
			s := string(z.Text())
			if pre == 0 {
				s = strings.Join(strings.Fields(s), " ")
				if s == "" {
					continue
				}
				if t := b.String(); href == "" && len(t) > 0 && !strings.HasSuffix(t, "\n") && !strings.HasSuffix(t, " ") {
					s = " " + s
				}
			}
			write(s)
		}
	}
}

// tidy is text with no run of more than one blank line.
func tidy(s string) string {
	lines := strings.Split(s, "\n")
	out := lines[:0]
	blank := 0
	for _, l := range lines {
		l = strings.TrimRight(l, " \t")
		if l == "" {
			blank++
			if blank > 1 {
				continue
			}
		} else {
			blank = 0
		}
		out = append(out, l)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// OffsetOf reads a fetch's offset argument, 0 when it names none.
func OffsetOf(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case string:
		i, _ := strconv.Atoi(n)
		return i
	}
	return 0
}
