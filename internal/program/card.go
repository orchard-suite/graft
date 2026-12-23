package program

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// A served tool's call may show on a live card in its conversation
// (ORC-0085): the shelf says how the card reads, and the gate tells the
// hub the call began, with the card read from the call's input, and each
// step the product tells as it works.

// Card is how a call of a shelf tool reads on its live card.
type Card struct {
	// Label names the tool on the card, as a person says it.
	Label string `yaml:"label"`
	// Title is the input the card leads with, as a path into the call's
	// input, such as body.intent.
	Title string `yaml:"title"`
	// Shows is the input the card shows as code, as a path into the
	// call's input, such as body.query, and As the language it is in.
	Shows string `yaml:"shows"`
	As    string `yaml:"as"`
	// Limit is the product's own limit on one call, as a duration.
	Limit string `yaml:"limit"`
}

// CardLanguages are the languages a card shows its input in.
var CardLanguages = []string{"sql", "json", "text"}

func (c *Card) check() error {
	label := strings.TrimSpace(c.Label)
	if label == "" || utf8.RuneCountInString(label) > 60 {
		return fmt.Errorf("label: name the tool as a person says it, in at most 60 characters")
	}
	for name, path := range map[string]string{"title": c.Title, "shows": c.Shows} {
		if path != "" && !validPath(path) {
			return fmt.Errorf("%s %q: want a path into the call's input, as body.query", name, path)
		}
	}
	switch {
	case c.Shows == "" && c.As != "":
		return fmt.Errorf("as says the language of the input shows names; name shows")
	case c.Shows != "" && !contains(CardLanguages, c.As):
		return fmt.Errorf("as %q: want one of %s", c.As, strings.Join(CardLanguages, ", "))
	}
	if c.Limit != "" {
		if _, err := c.LimitOf(); err != nil {
			return err
		}
	}
	return nil
}

// LimitOf is the product's own limit on one call, or 0 when it names none.
func (c *Card) LimitOf() (time.Duration, error) {
	if c.Limit == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(strings.TrimSpace(c.Limit))
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("limit %q: want a duration, as 2m", c.Limit)
	}
	return d, nil
}

func validPath(path string) bool {
	for _, part := range strings.Split(path, ".") {
		if !slug.MatchString(part) && !identifier(part) {
			return false
		}
	}
	return true
}

func identifier(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !(r == '_' || r == '-' || ('a' <= r && r <= 'z') || ('A' <= r && r <= 'Z') || ('0' <= r && r <= '9')) {
			return false
		}
	}
	return true
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// Read is the text at path in a call's input: a string as it stands, any
// other value as JSON. A body sent as a JSON string is read through. It
// answers "" when the input has nothing there.
func (c *Card) Read(input map[string]any, path string) string {
	if path == "" {
		return ""
	}
	var at any = input
	for _, part := range strings.Split(path, ".") {
		if s, ok := at.(string); ok {
			var inner any
			if json.Unmarshal([]byte(s), &inner) != nil {
				return ""
			}
			at = inner
		}
		m, ok := at.(map[string]any)
		if !ok {
			return ""
		}
		at = m[part]
	}
	switch v := at.(type) {
	case nil:
		return ""
	case string:
		return v
	default:
		raw, err := json.Marshal(v)
		if err != nil {
			return ""
		}
		return string(raw)
	}
}
