package desk

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path"
	"path/filepath"
	"strings"

	"github.com/orchard-suite/graft/internal/host"
	"github.com/orchard-suite/graft/internal/runtime/claude"
	"github.com/orchard-suite/graft/internal/store"
	"github.com/orchard-suite/graft/internal/vantage"
)

// What a chat on the shared host is handed beside its words (ORC-0063
// point 11): the files its person sent with a message, which the hub keeps
// and Graft puts in the sandbox's work folder before the message goes in;
// what one turn may spend, which the gate holds it to from the send on;
// Sprout's own tools, which the hub serves and the gate hands each call
// to under Graft's token; and on the way out, the pictures a tool handed
// the agent, which Graft keeps at the hub before the event that names
// them, so the hub's line never carries their bytes, and what each turn
// cost, as the gate counted it.

// sproutServer is the name Claude Code knows Sprout's own tools by, and
// sproutPath where on the handle port they are.
const (
	sproutServer = "sprout"
	sproutPath   = "/sprout/mcp"
)

// withSprout adds Sprout's own tools to a conversation's MCP servers, at
// the gate under its secret.
func withSprout(servers map[string]claude.MCPServer, handle, secret string) map[string]claude.MCPServer {
	out := map[string]claude.MCPServer{}
	for k, v := range servers {
		out[k] = v
	}
	out[sproutServer] = claude.MCPServer{URL: strings.TrimRight(handle, "/") + sproutPath, Headers: map[string]string{"Authorization": "Bearer " + secret}}
	return out
}

// ErrNoSprout is a call to Sprout's tools from a session that holds none.
var ErrNoSprout = errors.New("this session holds no Sprout tools")

// SproutMCP hands one MCP message from a session's Sprout tools to the
// hub, for the conversation the session is, and answers the hub's reply.
func (d *Desk) SproutMCP(ctx context.Context, session string, message []byte) ([]byte, error) {
	id, ok := strings.CutPrefix(session, hostedSession)
	if !ok {
		return nil, ErrNoSprout
	}
	v, err := d.gateViewOf(ctx, id)
	if errors.Is(err, ErrNoHandle) || (err == nil && !v.sprout) {
		return nil, ErrNoSprout
	}
	if err != nil {
		return nil, fmt.Errorf("read what the gate lends the conversation: %w", err)
	}
	return d.vantage.SproutMCP(ctx, id, message)
}

// handIn readies a send for the conversation's runner: its files go into
// the sandbox's work folder, its words say where, and what its turn may
// spend holds from now, and the model it runs on is the one the hub names,
// or its template's. Any other command goes as it came. A file that
// cannot be put in is named in the words as missing, and the turn goes on
// without it.
func (d *Desk) handIn(ctx context.Context, h *hosted, frame string) string {
	var c struct {
		Do      string         `json:"do"`
		Turn    string         `json:"turn"`
		Message string         `json:"message"`
		Words   string         `json:"words"`
		Files   []vantage.File `json:"files"`
		Runs    *host.Runs     `json:"runs"`
		Limits  *struct {
			USD  float64 `json:"usd"`
			More *struct {
				USD float64 `json:"usd"`
			} `json:"more"`
		} `json:"limits"`
	}
	if json.Unmarshal([]byte(frame), &c) != nil || c.Do != "send" {
		return frame
	}
	// The turn's spend is counted from what the gate counted of the session before it.
	if _, err := d.store.MarkTurn(ctx, h.id, hostedSession+h.id); err != nil {
		d.log.Warn("a shared turn's start not marked at the gate; its end is priced from the agent's own count", "conversation", h.id, "error", err)
	}
	if c.Limits != nil {
		hold := store.Hold{USD: max(0, c.Limits.USD), Tokens: d.prog.Limits.Tokens, Turn: c.Turn}
		if c.Limits.More != nil {
			hold.More = c.Limits.More.USD
		}
		if err := d.store.HoldBudget(ctx, hostedSession+h.id, hold); err != nil {
			d.log.Warn("a shared turn's cost limit not held; its person's budget holds it", "conversation", h.id, "error", err)
		}
	}
	if len(c.Files) == 0 && c.Runs == nil {
		return frame
	}
	var o map[string]json.RawMessage
	if json.Unmarshal([]byte(frame), &o) != nil {
		return frame
	}
	if len(c.Files) > 0 {
		o["words"], _ = json.Marshal(c.Words + d.putFiles(ctx, h, c.Message, c.Files))
		delete(o, "files")
	}
	if c.Runs != nil {
		delete(o, "runs")
		if runs, ok := d.movesTo(ctx, h, *c.Runs); ok {
			o["runs"], _ = json.Marshal(runs)
		}
	}
	b, err := json.Marshal(o)
	if err != nil {
		return frame
	}
	return string(b)
}

// movesTo is what a turn of a person's own conversation runs on, with its
// template's model where the hub names none; false where the conversation
// stays on what it is on, as a job's does.
func (d *Desk) movesTo(ctx context.Context, h *hosted, runs host.Runs) (host.Runs, bool) {
	d.mu.Lock()
	job, t := h.job, h.template
	d.mu.Unlock()
	if job != nil {
		return runs, false
	}
	model, err := d.hostedModel(ctx, t, vantage.Shared{Model: runs.Model})
	if err != nil {
		d.log.Warn("a shared conversation stays on its model; the one its turn asked for cannot run", "conversation", h.id, "error", err)
		return runs, false
	}
	runs.Model = model
	d.mu.Lock()
	h.model, h.effort = runs.Model, runs.Effort
	d.mu.Unlock()
	return runs, true
}

// ownFiles is where the hub keeps a conversation's files, under its API.
func ownFiles(id string) string { return "/sprout/shared/" + url.PathEscape(id) + "/attachments/" }

// putFiles puts a message's files in the sandbox's work folder, under
// attachments/<message>, and answers the words that say where each is.
// Every file has a name of its own there: a pasted picture is always
// called image.png, so a message often carries several of one name.
func (d *Desk) putFiles(ctx context.Context, h *hosted, message string, files []vantage.File) string {
	dir := path.Join("attachments", safeName(message))
	var lines []string
	taken := map[string]bool{}
	for _, f := range files {
		name := freeName(safeName(f.Name), taken)
		at := path.Join(dir, name)
		err := errors.New("the hub named it outside this conversation")
		if strings.HasPrefix(f.Path, ownFiles(h.id)) {
			err = d.putFile(ctx, h, f.Path, filepath.Join(d.cfg.WorkDir, at))
		}
		if err != nil {
			d.log.Warn("a sent file was not put in its sandbox", "conversation", h.id, "error", err)
			lines = append(lines, fmt.Sprintf("- %s: it did not reach your folder (%s)", name, err))
			continue
		}
		lines = append(lines, fmt.Sprintf("- %s (%s, %d bytes)", at, f.Type, f.Size))
	}
	return "\n\nThe person sent these files with this message, in your work folder:\n" + strings.Join(lines, "\n")
}

func (d *Desk) putFile(ctx context.Context, h *hosted, from, to string) error {
	r, err := d.vantage.File(ctx, from)
	if err != nil {
		return err
	}
	defer r.Close()
	return h.box.WS.Put(ctx, to, io.LimitReader(r, 1<<30))
}

// safeName is a name that stays one file in the folder it is put in.
func safeName(name string) string {
	name = strings.Map(func(r rune) rune {
		if r == '/' || r == '\\' || r < ' ' {
			return '_'
		}
		return r
	}, strings.TrimSpace(name))
	if name == "" || name == "." || name == ".." {
		return "file"
	}
	return name
}

// freeName is the name, numbered before its extension when an earlier file
// took it, and takes it.
func freeName(name string, taken map[string]bool) string {
	ext := path.Ext(name)
	free := name
	for n := 2; taken[free]; n++ {
		free = fmt.Sprintf("%s-%d%s", strings.TrimSuffix(name, ext), n, ext)
	}
	taken[free] = true
	return free
}

// pictureMost is the largest picture the hub keeps for the chat to show.
const pictureMost = 10 << 20

// shown is a tool's end as the hub hears it: each picture the runner put
// in the sandbox goes to the hub first, and the event names it by its path
// there. One that cannot be kept is left off; the tool's output still
// says it was there.
func (d *Desk) shown(ctx context.Context, h *hosted, line string) string {
	var f map[string]json.RawMessage
	if json.Unmarshal([]byte(line), &f) != nil {
		return line
	}
	var e map[string]json.RawMessage
	if json.Unmarshal(f["event"], &e) != nil {
		return line
	}
	var pictures []vantage.File
	if json.Unmarshal(e["pictures"], &pictures) != nil || len(pictures) == 0 {
		return line
	}
	kept := make([]vantage.File, 0, len(pictures))
	for _, p := range pictures {
		at, err := d.keepPicture(ctx, h, p)
		if err != nil {
			d.log.Warn("a picture a tool handed the agent was not kept for the chat", "conversation", h.id, "error", err)
			continue
		}
		kept = append(kept, at)
	}
	if len(kept) == 0 {
		delete(e, "pictures")
	} else {
		e["pictures"], _ = json.Marshal(kept)
	}
	f["event"], _ = json.Marshal(e)
	b, err := json.Marshal(f)
	if err != nil {
		return line
	}
	return string(b)
}

// keepPicture reads one picture out of the sandbox, keeps it at the hub,
// and lets it go in the sandbox.
func (d *Desk) keepPicture(ctx context.Context, h *hosted, p vantage.File) (vantage.File, error) {
	if !filepath.IsAbs(p.Path) || p.Size <= 0 || p.Size > pictureMost {
		return vantage.File{}, fmt.Errorf("the runner named a picture it may not hand on (%d bytes)", p.Size)
	}
	var b bytes.Buffer
	if err := h.box.WS.Get(ctx, p.Path, &limitWriter{w: &b, left: pictureMost}); err != nil {
		return vantage.File{}, err
	}
	_ = h.box.WS.Remove(ctx, p.Path)
	return d.vantage.PutPicture(ctx, h.id, p.Type, b.Bytes())
}

// limitWriter takes at most left bytes, and fails past them.
type limitWriter struct {
	w    io.Writer
	left int64
}

func (l *limitWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > l.left {
		return 0, errors.New("the picture is larger than the hub keeps")
	}
	l.left -= int64(len(p))
	return l.w.Write(p)
}

// costed is a turn's end as the hub keeps it: what the turn cost is what
// the gate counted of its session since the turn began, priced at the
// catalog's prices. The agent's own running total carries a resumed
// session's earlier turns, so it stands only where the gate cannot price
// a model it called, or never marked the turn. The next turn the agent
// begins itself is counted from here.
func (d *Desk) costed(ctx context.Context, h *hosted, line string) string {
	ctx = context.WithoutCancel(ctx)
	request := hostedSession + h.id
	base, err := d.store.TurnBase(ctx, h.id)
	if err == nil && base != nil {
		var usage []store.ModelUsage
		if usage, err = d.store.GateUsage(ctx, request); err == nil {
			if usd, unpriced := d.priced(ctx, usage, base); unpriced == 0 {
				line = withCost(line, usd)
			}
		}
	}
	if err != nil {
		d.log.Warn("a shared turn's spend not read at the gate; it keeps the agent's own count", "conversation", h.id, "error", err)
	}
	if _, err := d.store.MarkTurn(ctx, h.id, request); err != nil {
		d.log.Warn("a shared turn's end not marked at the gate", "conversation", h.id, "error", err)
	}
	return line
}

// withCost is a turn's event that says it cost usd.
func withCost(line string, usd float64) string {
	var f map[string]json.RawMessage
	if json.Unmarshal([]byte(line), &f) != nil {
		return line
	}
	var e map[string]any
	if json.Unmarshal(f["event"], &e) != nil {
		return line
	}
	e["costUsd"] = usd
	raw, err := json.Marshal(e)
	if err != nil {
		return line
	}
	f["event"] = raw
	b, err := json.Marshal(f)
	if err != nil {
		return line
	}
	return string(b)
}

// writeAt is the share of a turn's cost it may spend at work: the rest is
// held back for the agent to write what it did and what is left
// (GRF-6002).
const writeAt = 0.8

// windID begins the id of the desk's own command to a runner, whose
// answer stays here.
const windID = "graft-wind-"

// nearCost tells the runner once that the turn spent its working share of
// what it may cost: the runner moves it to the bigger budget its send
// allowed (grew), or has the agent end it in its own words. The gate still
// refuses the turn's next model call past the whole of it.
func (d *Desk) nearCost(ctx context.Context, h *hosted) {
	request := hostedSession + h.id
	b, err := d.store.Budget(ctx, request)
	if err != nil || b == nil || b.Turn == "" || b.Told || b.Spent != "" {
		return
	}
	usage, err := d.store.GateUsage(ctx, request)
	if err != nil {
		d.log.Warn("a shared turn's spend not read at the gate; it is not told to wind down", "conversation", h.id, "error", err)
		return
	}
	usd, unpriced := d.priced(ctx, usage, b.Baseline)
	if usd < b.USD*writeAt && (b.Tokens <= 0 || float64(unpriced) < float64(b.Tokens)*writeAt) {
		return
	}
	frame, _ := json.Marshal(map[string]string{"id": windID + b.Turn, "do": "wind-down", "conversation": h.id, "turn": b.Turn})
	select {
	case h.in <- string(frame):
	default:
		// Its line is full: the next call tells it.
		return
	}
	if err := d.store.ToldBudget(ctx, request, b.Turn); err != nil {
		d.log.Warn("a shared turn told to wind down may be told again", "conversation", h.id, "error", err)
	}
}

// grew moves the gate's hold on the turn to the bigger budget its send
// allowed, never to a number the runner says, counted from where the turn
// began; and says in the event what the turn had spent by then.
func (d *Desk) grew(ctx context.Context, h *hosted, line string) string {
	var f struct {
		Event struct {
			Turn string `json:"turn"`
		} `json:"event"`
	}
	request := hostedSession + h.id
	if json.Unmarshal([]byte(line), &f) != nil {
		return line
	}
	if err := d.store.GrowBudget(ctx, request, f.Event.Turn); err != nil {
		d.log.Warn("a shared turn's bigger budget not held; it ends at its first one", "conversation", h.id, "error", err)
	}
	b, err := d.store.Budget(ctx, request)
	if err != nil || b == nil {
		return line
	}
	usage, err := d.store.GateUsage(ctx, request)
	if err != nil {
		return line
	}
	if usd, unpriced := d.priced(ctx, usage, b.Baseline); unpriced == 0 {
		line = withCost(line, usd)
	}
	return line
}

// spentTurn says why the gate stopped the conversation's turn at the cost
// its send allowed, or empty where it did not.
func (d *Desk) spentTurn(ctx context.Context, h *hosted) string {
	b, err := d.store.Budget(context.WithoutCancel(ctx), hostedSession+h.id)
	if err != nil || b == nil {
		return ""
	}
	return b.Spent
}

// limited is a turn's end as the hub hears it when the gate stopped the
// turn at its cost: stopped, at its limit, for its person to go on with.
func limited(line, why string) string {
	var f map[string]json.RawMessage
	if json.Unmarshal([]byte(line), &f) != nil {
		return line
	}
	var e map[string]any
	if json.Unmarshal(f["event"], &e) != nil {
		return line
	}
	e["outcome"], e["limit"], e["resumable"], e["error"] = "stopped", "cost", true, why
	raw, err := json.Marshal(e)
	if err != nil {
		return line
	}
	f["event"] = raw
	b, err := json.Marshal(f)
	if err != nil {
		return line
	}
	return string(b)
}

// keepOpen keeps the files of a conversation open here now, as they
// stand, for a copy of it to start from; one not open here kept its own
// when its sandbox ended.
func (d *Desk) keepOpen(ctx context.Context, id string) {
	d.mu.Lock()
	h := d.hosted[id]
	d.mu.Unlock()
	if h == nil || h.box == nil {
		return
	}
	if err := d.keepFiles(ctx, id, h.box.WS); err != nil {
		d.log.Warn("an open conversation's files not kept for its copy; the copy starts from what was kept before", "conversation", id, "error", err)
	}
}
