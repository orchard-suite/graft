package desk

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
)

// The forge reads some lines of a comment or a description as commands. The
// gate merges and approves nothing, so it reads the words of each change it
// lends and refuses one that would.

// forgeCommand is a line the forge would take as a merge or an approval.
var forgeCommand = regexp.MustCompile(`(?im)^[\s>]*/(merge|ship|approve|submit_review)\b`)

// ForgeWords refuses a change to the forge whose words would merge or
// approve, and one whose words the gate cannot read.
func ForgeWords(contentType string, body []byte, query string) error {
	words, err := url.ParseQuery(query)
	if err != nil {
		return unreadWords()
	}
	texts := valuesOf(words)
	if len(bytes.TrimSpace(body)) > 0 {
		kind, _, _ := mime.ParseMediaType(contentType)
		switch kind {
		case "application/json":
			more, err := stringsIn(body)
			if err != nil {
				return unreadWords()
			}
			texts = append(texts, more...)
		case "application/x-www-form-urlencoded":
			form, err := url.ParseQuery(string(body))
			if err != nil {
				return unreadWords()
			}
			texts = append(texts, valuesOf(form)...)
		default:
			return unreadWords()
		}
	}
	for _, t := range texts {
		if forgeCommand.MatchString(t) {
			return &Refusal{http.StatusForbidden, "these words hold a line the forge would take as a merge or an approval, and the gate lends neither. Say it another way, and leave the merge to a person"}
		}
	}
	return nil
}

func unreadWords() *Refusal {
	return &Refusal{http.StatusUnsupportedMediaType, "the gate reads a change to the forge before it lends it: send it as JSON or as a form"}
}

func valuesOf(v url.Values) []string {
	var out []string
	for _, texts := range v {
		out = append(out, texts...)
	}
	return out
}

// stringsIn is every string a JSON document holds, a repeated key's too.
func stringsIn(raw []byte) ([]string, error) {
	if !json.Valid(raw) {
		return nil, errors.New("not one JSON document")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	var out []string
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		if s, ok := tok.(string); ok {
			out = append(out, s)
		}
	}
}
