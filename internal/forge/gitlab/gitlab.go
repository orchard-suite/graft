// Package gitlab is the GitLab adapter of the forge crossing: where git
// reaches a repository, and the token it sends.
package gitlab

import (
	"context"
	"strings"

	"github.com/orchard-suite/graft/internal/forge"
)

// Forge speaks to one GitLab.
type Forge struct {
	web    string
	tokens forge.Tokens
}

// New returns the adapter for the GitLab at web. tokens gives the token
// for a repository: a project or group access token.
func New(web string, tokens forge.Tokens) *Forge {
	return &Forge{web: strings.TrimRight(web, "/"), tokens: tokens}
}

func (f *Forge) Kind() string                { return "gitlab" }
func (f *Forge) CloneURL(repo string) string { return f.web + "/" + repo + ".git" }

func (f *Forge) Basic(ctx context.Context, repo string) (string, string, error) {
	tok, err := f.tokens(ctx, repo)
	return "oauth2", tok, err
}

func (f *Forge) AsPerson(token string) (string, string) { return "oauth2", token }
