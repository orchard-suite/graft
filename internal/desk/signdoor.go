package desk

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"

	kit "github.com/orchard-suite/platformkit/v3/annals"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"

	"github.com/orchard-suite/graft/internal/annals"
	"github.com/orchard-suite/graft/internal/runtime/claude"
)

// The sign door lends a conversation on the shared host the signature its
// landing proof needs (ORC-0077 point 7): release-damnit signs the proof
// with ssh-keygen, through the SSH agent the sandbox's engine serves, and
// the engine sends each signature it is asked for here. The gate signs it
// with the deployment's key, which never enters a sandbox, and signs
// nothing but a landing proof: the request must be ssh-keygen's signed
// data under release-damnit's namespace.

// proofNamespace is the namespace release-damnit signs landing proofs
// under, which the signed data names.
const proofNamespace = "release-damnit-landing"

// sshsigMagic opens the data ssh-keygen -Y sign asks an agent to sign.
const sshsigMagic = "SSHSIG"

// signFor is what a signature is asked for: the SSH agent's flags and the
// data.
type signFor struct {
	Data  []byte
	Flags agent.SignatureFlags
}

// Sign signs a landing proof for a conversation open on the shared host
// whose template changes repositories, and answers the signature in SSH's
// wire form.
func (d *Desk) Sign(ctx context.Context, session string, data []byte, flags uint32) ([]byte, error) {
	conversation, ok := strings.CutPrefix(session, hostedSession)
	if !ok {
		return nil, ErrNoHandle
	}
	t, person, err := d.hostedChange(ctx, conversation)
	if err != nil {
		return nil, err
	}
	step := annals.Step{Verb: "conversation.signed", Items: []kit.Item{{System: "graft", Kind: "signing_key", ID: "landing", Access: "use"}},
		Labels: map[string]string{"template": t.Key(), "agent": t.Name, "conversation": conversation}}
	sig, err := d.signProof(signFor{Data: data, Flags: agent.SignatureFlags(flags)})
	d.annals.PostLive(ctx, hostedSession+conversation, person, d.liveStep(), forgeJudged(step, err))
	return sig, err
}

func (d *Desk) signProof(f signFor) ([]byte, error) {
	if ns, err := sshsigNamespace(f.Data); err != nil || ns != proofNamespace {
		return nil, &Refusal{http.StatusForbidden, "the gate signs a landing proof alone: ssh-keygen's signed data under the namespace " + proofNamespace}
	}
	key, err := d.landingKey()
	if err != nil {
		return nil, err
	}
	algorithm := ""
	if key.PublicKey().Type() == ssh.KeyAlgoRSA {
		switch {
		case f.Flags&agent.SignatureFlagRsaSha512 != 0:
			algorithm = ssh.KeyAlgoRSASHA512
		case f.Flags&agent.SignatureFlagRsaSha256 != 0:
			algorithm = ssh.KeyAlgoRSASHA256
		}
	}
	var sig *ssh.Signature
	if signer, ok := key.(ssh.AlgorithmSigner); ok && algorithm != "" {
		sig, err = signer.SignWithAlgorithm(rand.Reader, f.Data, algorithm)
	} else {
		sig, err = key.Sign(rand.Reader, f.Data)
	}
	if err != nil {
		return nil, err
	}
	return ssh.Marshal(sig), nil
}

// sshsigNamespace is the namespace of the data ssh-keygen -Y sign has an
// agent sign: the magic, then the namespace, reserved, hash algorithm,
// and hash, each as an SSH string.
func sshsigNamespace(data []byte) (string, error) {
	rest, ok := bytes.CutPrefix(data, []byte(sshsigMagic))
	if !ok {
		return "", errors.New("not ssh-keygen's signed data")
	}
	var blob struct {
		Namespace string
		Reserved  string
		Hash      string
		Digest    []byte
	}
	if err := ssh.Unmarshal(rest, &blob); err != nil {
		return "", err
	}
	return blob.Namespace, nil
}

// errNoLandingKey is a signature asked of a Graft with no key to sign it.
var errNoLandingKey = &Refusal{http.StatusServiceUnavailable, "this Graft holds no key to sign a landing proof: its GRAFT_SIGNING_KEY_FILE is not set"}

// landingKey is the deployment's signing key, read once.
func (d *Desk) landingKey() (ssh.Signer, error) {
	d.keyOnce.Do(func() {
		if d.cfg.SigningKeyFile == "" {
			d.keyErr = errNoLandingKey
			return
		}
		raw, err := os.ReadFile(d.cfg.SigningKeyFile)
		if err != nil {
			d.keyErr = fmt.Errorf("the landing key is not read: %w", err)
			return
		}
		d.landKey, d.keyErr = ssh.ParsePrivateKey(raw)
	})
	return d.landKey, d.keyErr
}

// lentSigning is the git settings and the engine's signer a conversation
// that lands its own change gets: git signs with the deployment's public
// key, whose private half the engine's agent asks the gate to use. None
// where this Graft holds no key.
func (d *Desk) lentSigning() ([][2]string, *claude.Signer) {
	key, err := d.landingKey()
	if err != nil {
		return nil, nil
	}
	public := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key.PublicKey())))
	pairs := [][2]string{{"gpg.format", "ssh"}, {"user.signingkey", "key::" + public}}
	return pairs, &claude.Signer{URL: strings.TrimRight(d.cfg.HandleURL, "/") + signPath, Key: public}
}

// signPath is where on the handle port the sign door is.
const signPath = "/sign"
