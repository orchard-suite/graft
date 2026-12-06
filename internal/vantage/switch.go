package vantage

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
)

// A switch turns a personal live template on for a whole organization
// (ORC-0067): an admin sets it once in the hub, with the template's
// version, and it is the consent for every person, as an install is for a
// workspace. Graft reads it back before a session holds the template, so
// the hub's word that a session holds it never stands alone.

// Switch is an organization's switch for a personal live template, as the
// hub answers it now.
type Switch struct {
	Template string `json:"template"`
	// Version is the version of the template the admin switched on.
	Version int `json:"version"`
	// On says the switch is on; By is the admin who set it.
	On bool   `json:"on"`
	By string `json:"by"`
	// Covers says the person asked about is one of the organization's.
	Covers bool `json:"covers"`
}

// ErrNoSwitch is a template the hub holds no switch for, or does not show
// Graft.
var ErrNoSwitch = errors.New("vantage: no such switch")

// Switch reads the organization's switch for a personal live template
// back from the hub, and whether it covers person:
// `GET /switches/{template}?person=`.
func (c *Client) Switch(ctx context.Context, template, person string) (Switch, error) {
	path := "/switches/" + url.PathEscape(template) + "?person=" + url.QueryEscape(strings.ToLower(person))
	var out Switch
	err := c.do(ctx, http.MethodGet, path, nil, "", &out)
	var e *Error
	if errors.As(err, &e) && e.Status == http.StatusNotFound {
		return Switch{}, ErrNoSwitch
	}
	return out, err
}

// PutSwitch keeps an organization's switch on the fake. It covers every
// person but those named outside.
func (f *Fake) PutSwitch(sw Switch, outside ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.switches == nil {
		f.switches = map[string]fakeSwitch{}
	}
	f.switches[sw.Template] = fakeSwitch{sw: sw, outside: outside}
}

type fakeSwitch struct {
	sw      Switch
	outside []string
}

func (f *Fake) Switch(_ context.Context, template, person string) (Switch, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Down {
		return Switch{}, errDown
	}
	got, ok := f.switches[template]
	if !ok {
		return Switch{}, ErrNoSwitch
	}
	sw := got.sw
	sw.Covers = true
	for _, out := range got.outside {
		sw.Covers = sw.Covers && !strings.EqualFold(out, person)
	}
	return sw, nil
}
