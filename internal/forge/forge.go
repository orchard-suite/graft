// Package forge is the crossing to where repositories live. Graft asks a
// forge for the same few things whichever one it is: where git reaches a
// repository, and with what credential, for the gate's forge door.
package forge

import (
	"context"
)

// Forge is one forge, as Graft uses it. A repository is named by its
// path there, such as acme/api.
type Forge interface {
	// Kind is the forge's name: github or gitlab.
	Kind() string
	// CloneURL is where git clones the repository from, over HTTPS.
	CloneURL(repo string) string
	// Basic is the user and token git sends for the repository over
	// HTTPS, which the gate's forge door adds to a call it lends.
	Basic(ctx context.Context, repo string) (user, token string, err error)
	// AsPerson is the user and password git sends with a person's own
	// token from the forge's sign-in.
	AsPerson(token string) (user, password string)
}

// Tokens gives the token that reaches one repository.
type Tokens func(ctx context.Context, repo string) (string, error)
