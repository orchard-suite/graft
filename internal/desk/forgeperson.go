package desk

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/orchard-suite/graft/internal/seal"
	"github.com/orchard-suite/graft/internal/signin"
	"github.com/orchard-suite/graft/internal/store"
)

// A person signs in to the forge once, on Graft's page, and git in each of
// their conversations that holds a forge tool reaches the program's
// repositories as them: the forge holds each call to what they may do
// there, and the gate to the program's repositories. The grant is kept
// sealed beside their grant at the estate's sign-in, and no sandbox holds
// it (GRF-2009).

// ErrNoForgeSignIn is a Graft with no forge sign-in and seal set.
var ErrNoForgeSignIn = errors.New("this Graft has no forge sign-in and seal set, so git reaches the forge as no person")

// forgeCallback is where on Graft's page the forge sends a person back.
const forgeCallback = "/api/forge/callback"

// ForgeConnectPath is where on Graft's page a person signs in to the forge.
const ForgeConnectPath = "/api/forge/connect"

func (d *Desk) forgeRedirect() string { return d.cfg.PublicURL + forgeCallback }

// ForgeConnect starts person's sign-in at the forge, and answers where to
// send them. person is who Graft's front door signed in.
func (d *Desk) ForgeConnect(ctx context.Context, person string) (string, error) {
	if d.forgeSignIn == nil || d.sealer == nil {
		return "", ErrNoForgeSignIn
	}
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	state := hex.EncodeToString(b)
	if err := d.store.AskConsent(ctx, state, store.Consent{Person: person, Provider: forgeProvider}); err != nil {
		return "", err
	}
	return d.forgeSignIn.ConsentURL(signin.Consent{Person: person, State: state, Redirect: d.forgeRedirect()})
}

// ForgeConnected takes the forge's answer to a sign-in, and keeps the
// grant under the person who asked it. The front door must sign the same
// person in on the way back: a link to the forge's answer reaches nobody
// else's conversations.
func (d *Desk) ForgeConnected(ctx context.Context, person, state, code string) error {
	asked, err := d.store.TakeConsent(ctx, state, consentWithin)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return ErrConsentRefused
	case err != nil:
		return err
	case asked.Provider != forgeProvider || !strings.EqualFold(asked.Person, person):
		d.log.Warn("forge sign-in refused: it was asked by someone other than who came back")
		return ErrConsentRefused
	case d.forgeSignIn == nil || d.sealer == nil:
		return ErrNoForgeSignIn
	}
	g, err := d.forgeSignIn.Redeem(ctx, signin.Consent{Person: person, State: state, Redirect: d.forgeRedirect()}, code)
	if err != nil {
		return err
	}
	person = strings.ToLower(person)
	if err := d.keepGrant(ctx, person, forgeProvider, g); err != nil {
		return err
	}
	d.forgeTrade.Lock()
	delete(d.forgePasses, person)
	d.forgeTrade.Unlock()
	d.log.Info("a person signed in at the forge", "provider", d.forgeSignIn.Name())
	return nil
}

// ForgeDeclined forgets a forge sign-in the person did not finish.
func (d *Desk) ForgeDeclined(ctx context.Context, state string) {
	_, _ = d.store.TakeConsent(ctx, state, consentWithin)
}

// forgeAsPerson is the user and password git sends as person, from their
// pass at the forge.
func (d *Desk) forgeAsPerson(ctx context.Context, person string) (string, string, error) {
	token, err := d.forgeToken(ctx, person)
	if err != nil {
		return "", "", err
	}
	user, password := d.forge.AsPerson(token)
	return user, password, nil
}

// forgeToken is person's own token at the forge. One they have not signed
// in for is refused with the link that signs them in.
func (d *Desk) forgeToken(ctx context.Context, person string) (string, error) {
	pass, err := d.forgePass(ctx, person)
	switch {
	case errors.Is(err, ErrNoForgeSignIn):
		return "", &Refusal{http.StatusServiceUnavailable, err.Error()}
	case errors.Is(err, consentNeeded):
		return "", &Refusal{http.StatusForbidden, person + " has not signed in to the forge for their conversations yet. Give them this link to sign in, once; then fetch or push again: " + d.cfg.PublicURL + ForgeConnectPath}
	case err != nil:
		return "", err
	}
	return pass.Token, nil
}

// forgePass is person's pass at the forge: kept until shortly before it
// ends, else traded for their sealed grant, which is sealed again as the
// forge renewed it. Another copy of Graft may renew the grant first, which
// spends the one this copy read: the grant is read again once before it
// is taken as gone.
func (d *Desk) forgePass(ctx context.Context, person string) (signin.Pass, error) {
	if d.forgeSignIn == nil || d.sealer == nil {
		return signin.Pass{}, ErrNoForgeSignIn
	}
	person = strings.ToLower(person)
	d.forgeTrade.Lock()
	defer d.forgeTrade.Unlock()
	if p, ok := d.forgePasses[person]; ok && d.now().Add(passEarly).Before(p.Until) {
		return p, nil
	}
	var read *seal.Sealed
	for {
		sealed, err := d.store.Grant(ctx, person, forgeProvider)
		switch {
		case err != nil:
			return signin.Pass{}, err
		case sealed == nil:
			return signin.Pass{}, consentNeeded
		case read != nil && *sealed == *read:
			// Nobody renewed it since: it no longer stands.
			_ = d.store.DropGrant(ctx, person, forgeProvider)
			return signin.Pass{}, consentNeeded
		}
		read = sealed
		plain, err := seal.Open(ctx, d.sealer, *sealed)
		if errors.Is(err, seal.ErrOtherKey) {
			_ = d.store.DropGrant(ctx, person, forgeProvider)
			return signin.Pass{}, consentNeeded
		}
		if err != nil {
			return signin.Pass{}, err
		}
		var g signin.Grant
		if err := json.Unmarshal(plain, &g); err != nil {
			return signin.Pass{}, err
		}
		p, renewed, err := d.forgeSignIn.Pass(ctx, g, signin.Agent{}, "", nil)
		if errors.Is(err, signin.ErrConsent) {
			continue
		}
		if err != nil {
			return signin.Pass{}, err
		}
		if renewed != g {
			if err := d.keepGrant(ctx, person, forgeProvider, renewed); err != nil {
				d.log.Warn("renewed forge grant not kept", "error", err)
			}
		}
		d.forgePasses[person] = p
		return p, nil
	}
}
