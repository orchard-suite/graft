package desk

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/orchard-suite/graft/internal/forge"
	"github.com/orchard-suite/graft/internal/store"
	"github.com/orchard-suite/graft/internal/vantage"
)

// A request's ticket is where its people read it and answer it. A request
// files its ticket as an item in its repository's work kind in Vantage
// (GRF-5007). A request filed before that keeps its forge issue until it
// ends, and is never moved.

// ticketing is one place a ticket lives, as the desk uses it.
type ticketing interface {
	// describe writes the ticket's description again.
	describe(ctx context.Context, r *store.Request, body string) error
	// write puts a note on the ticket, and says where it is.
	write(ctx context.Context, r *store.Request, body string) (store.RunNote, error)
	// live says the ticket takes each run as it goes, its start, steps,
	// and end (VAN-3065), in place of a comment a run.
	live() bool
	// edit writes one of Graft's comments again, on a ticket that is not
	// live.
	edit(ctx context.Context, r *store.Request, note store.RunNote, body string) error
	// attach keeps a file on the ticket, and answers the address a note
	// links it by; errNoFiles when the ticket takes none. pic says what a
	// picture shows, where the ticket keeps that.
	attach(ctx context.Context, r *store.Request, name, contentType string, data []byte, pic vantage.Picture) (string, error)
	// words are what was said on the ticket since the request last read
	// it, oldest first. Reading them moves the request's mark past them.
	words(ctx context.Context, r *store.Request) ([]word, error)
	// read is a file a word brought, by its ref: at most max bytes of it;
	// errNoFiles when the ticket lets Graft read none.
	read(ctx context.Context, r *store.Request, ref string, max int64) ([]byte, error)
	// trailer is the line under each of the request's commits that names
	// the ticket, and names says a message carries it.
	trailer(r *store.Request) string
	names(r *store.Request, msg string) bool
}

// errNoFiles is a ticket that takes no file from Graft, or lets it read
// none a person attached.
var errNoFiles = forge.ErrNoUploads

// word is one thing said or done on a ticket. Who is the sign-in address
// of a person who said it; Why, when set, is why it counts for nothing.
// On an item, To is the run a note was written to, or the next round;
// Pick is the answer a person picked from a question's options; and Act is
// what a person did about a run that ended asking for them (VAN-3065).
type word struct {
	Ref   string
	Seen  int64
	At    string
	URL   string
	Body  string
	Who   string
	Why   string
	Files []wordFile
	To    string
	Pick  string
	Act   string
}

// wordFile is a file a word brought: Ref names it to its ticket.
type wordFile struct {
	Ref  string
	Name string
}

// tickets is where the request's ticket lives, or nil when it has none.
func (d *Desk) tickets(r *store.Request) ticketing {
	switch {
	case r.Ticket == nil:
		return nil
	case r.Ticket.Item != "":
		return &itemTicket{d: d}
	default:
		return &issueTicket{d: d}
	}
}

// itemTicket is a request's ticket as a Vantage item.
type itemTicket struct{ d *Desk }

func (t *itemTicket) describe(ctx context.Context, r *store.Request, body string) error {
	if r.Handed != nil {
		// A person wrote the item handed over; its body stays theirs, and
		// what Graft would have written there is a note.
		_, err := t.write(ctx, r, body)
		return err
	}
	return t.d.tracker(r).Describe(ctx, r.Ticket.Item, vantage.Filing{Body: body, Labels: t.d.planLabels(ctx, r, prefixOf(r.Ticket.Item))})
}

// planLabels are the labels a plan gives its item: its size, on the scale
// its kind draws, from the lines the build plan says it will change.
func (d *Desk) planLabels(ctx context.Context, r *store.Request, kind string) map[string]string {
	if r.Plan == nil {
		return nil
	}
	k, err := d.kindOf(ctx, r, kind)
	if err != nil {
		return nil
	}
	scale := k.Choices("size")
	if len(scale) == 0 {
		return nil
	}
	lines := r.Plan.Build.Size.Lines
	at := len(scale) / 2
	switch {
	case lines <= smallChange:
		at = 0
	case lines > largeChange:
		at = len(scale) - 1
	}
	return map[string]string{"size": scale[at]}
}

// A plan of at most smallChange lines is the smallest size its kind draws,
// one of more than largeChange the largest, and one between the middle.
const (
	smallChange = 80
	largeChange = 400
)

func (t *itemTicket) write(ctx context.Context, r *store.Request, body string) (store.RunNote, error) {
	text := body
	if len(text) > vantage.NoteMax {
		// A note the hub would refuse goes on the item as a file, with its
		// start as the note.
		name := fmt.Sprintf("%s-%d.md", r.ID, t.d.now().UnixNano())
		if _, err := t.d.tracker(r).Attach(ctx, r.Ticket.Item, name, "text/markdown", []byte(body), vantage.Picture{}); err != nil {
			return store.RunNote{}, err
		}
		more := fmt.Sprintf("\n\nThe whole note is the file `%s` on this item.", name)
		text = clip(body, vantage.NoteMax-len(more)-4) + more
	}
	if err := t.d.tracker(r).Note(ctx, r.Ticket.Item, text); err != nil {
		return store.RunNote{}, err
	}
	return store.RunNote{URL: r.Ticket.URL}, nil
}

func (t *itemTicket) live() bool { return true }

func (t *itemTicket) edit(context.Context, *store.Request, store.RunNote, string) error {
	return errors.New("an item keeps its notes as they were written")
}

func (t *itemTicket) attach(ctx context.Context, r *store.Request, name, contentType string, data []byte, pic vantage.Picture) (string, error) {
	return t.d.tracker(r).Attach(ctx, r.Ticket.Item, name, contentType, data, pic)
}

func (t *itemTicket) words(ctx context.Context, r *store.Request) ([]word, error) {
	kind, _, _ := strings.Cut(r.Ticket.Item, "-")
	var out []word
	// Files a person attached wait for the next note they write, which
	// they came with.
	pending := map[string][]wordFile{}
	for range 50 {
		changes, next, err := t.d.tracker(r).Changes(ctx, r.Seen, []string{kind})
		if err != nil {
			return nil, err
		}
		for _, c := range changes {
			if c.Item != r.Ticket.Item {
				continue
			}
			w := word{Ref: fmt.Sprint(c.Position), Seen: c.Position, At: c.At, URL: r.Ticket.URL, To: c.Addressee(), Pick: c.Picked(), Act: c.Acted()}
			switch {
			case c.Type == "attached" && c.Person():
				pending[c.Actor] = append(pending[c.Actor], wordFile{Ref: c.Data.FileID, Name: c.Data.Name})
				continue
			case c.Said() == "" && w.Act == "":
				continue
			case c.ActorKind == "app":
				w.Why = "an app wrote it"
			case !c.Person():
				w.Why = "an agent wrote it"
			default:
				w.Who = strings.ToLower(c.Actor)
				w.Files, pending[c.Actor] = pending[c.Actor], nil
			}
			w.Body = c.Said()
			out = append(out, w)
		}
		if next <= r.Seen || len(changes) == 0 {
			break
		}
		r.Seen = next
	}
	for who, files := range pending {
		if len(files) > 0 {
			out = append(out, word{Ref: "files:" + who, URL: r.Ticket.URL, Who: strings.ToLower(who), Files: files})
		}
	}
	return out, nil
}

func (t *itemTicket) read(ctx context.Context, r *store.Request, ref string, max int64) ([]byte, error) {
	return t.d.tracker(r).Download(ctx, r.Ticket.Item, ref, max)
}

func (t *itemTicket) trailer(r *store.Request) string { return "Work: " + r.Ticket.Item }

func (t *itemTicket) names(r *store.Request, msg string) bool {
	for _, l := range strings.Split(msg, "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(l), ":"); ok && strings.EqualFold(k, "Work") && strings.TrimSpace(v) == r.Ticket.Item {
			return true
		}
	}
	return false
}

// issueTicket is the forge issue of a request filed before its ticket
// was an item.
type issueTicket struct{ d *Desk }

func (t *issueTicket) describe(ctx context.Context, r *store.Request, body string) error {
	return t.d.forge.UpdateIssue(ctx, r.Repo, r.Ticket.Number, body)
}

func (t *issueTicket) write(ctx context.Context, r *store.Request, body string) (store.RunNote, error) {
	posted, err := t.d.forge.CommentIssue(ctx, r.Repo, r.Ticket.Number, body)
	return store.RunNote{ID: posted.ID, URL: posted.URL}, err
}

func (t *issueTicket) live() bool { return false }

func (t *issueTicket) edit(ctx context.Context, r *store.Request, note store.RunNote, body string) error {
	return t.d.forge.EditComment(ctx, r.Repo, r.Ticket.Number, note.ID, body)
}

func (t *issueTicket) attach(ctx context.Context, r *store.Request, name, contentType string, data []byte, _ vantage.Picture) (string, error) {
	return t.d.forge.Attach(ctx, r.Repo, name, contentType, data)
}

func (t *issueTicket) words(ctx context.Context, r *store.Request) ([]word, error) {
	comments, err := t.d.forge.Comments(ctx, r.Repo, r.Ticket.Number, r.Seen)
	if err != nil {
		return nil, err
	}
	out := make([]word, 0, len(comments))
	for _, c := range comments {
		w := word{Ref: fmt.Sprint(c.ID), Seen: c.ID, At: c.At, URL: c.URL, Body: c.Body}
		switch {
		case c.Author.Mine:
			w.Why = "Graft's own comment"
		case c.Author.Bot:
			w.Why = "a bot's comment"
		default:
			who, err := t.d.forge.Email(ctx, r.Repo, c.Author)
			if err != nil {
				return nil, fmt.Errorf("read the address of a comment's author: %w", err)
			}
			if who == "" {
				w.Why = "no sign-in address is known for its author: the author shows none on their forge profile"
			}
			w.Who = strings.ToLower(who)
		}
		for _, u := range c.Uploads {
			w.Files = append(w.Files, wordFile{Ref: u.Ref, Name: u.Name})
		}
		out = append(out, w)
	}
	return out, nil
}

func (t *issueTicket) read(ctx context.Context, r *store.Request, ref string, max int64) ([]byte, error) {
	return t.d.forge.Upload(ctx, r.Repo, ref, max)
}

func (t *issueTicket) trailer(r *store.Request) string { return issueTrailer(r.Ticket.Number) }

func (t *issueTicket) names(r *store.Request, msg string) bool {
	return namesIssue(msg, r.Ticket.Number)
}
