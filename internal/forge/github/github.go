// Package github is the GitHub adapter of the forge crossing: where git
// reaches a repository, and the token it sends.
package github

import (
	"context"
	"strings"

	"github.com/orchard-suite/graft/internal/forge"
)

// Forge speaks to one GitHub: github.com, or a GitHub Enterprise Server.
type Forge struct {
	web    string
	tokens forge.Tokens
}

// APIBase is the REST API of the GitHub whose web address is web.
func APIBase(web string) string {
	web = strings.TrimRight(web, "/")
	if web == "https://github.com" {
		return "https://api.github.com"
	}
	return web + "/api/v3"
}

// New returns the adapter for the GitHub at web. tokens gives the token
// for a repository.
func New(web string, tokens forge.Tokens) *Forge {
	return &Forge{web: strings.TrimRight(web, "/"), tokens: tokens}
}

func (f *Forge) Kind() string                { return "github" }
func (f *Forge) CloneURL(repo string) string { return f.web + "/" + repo + ".git" }

func (f *Forge) Basic(ctx context.Context, repo string) (string, string, error) {
	tok, err := f.tokens(ctx, repo)
	return "x-access-token", tok, err
}

func (f *Forge) AsPerson(token string) (string, string) { return "x-access-token", token }
