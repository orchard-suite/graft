package claude

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// A conversation that lands its own change signs its landing proof with a
// key it never holds (ORC-0077 point 7): ssh-keygen signs through an SSH
// agent, and the engine serves one in the sandbox that holds only the
// key's public half and asks the gate for each signature, under the
// conversation's secret. The gate decides what it signs.

// Signer is where a conversation's signatures come from: the gate's sign
// door, and the public key it signs for.
type Signer struct {
	URL string `json:"url"`
	// Key is the public key, as an authorized_keys line.
	Key string `json:"key"`
}

// errLentAgent is every agent request but a list or a signature.
var errLentAgent = errors.New("this agent lends the gate's signature alone")

// lentAgent is an SSH agent whose one key the gate signs with.
type lentAgent struct {
	url, token string
	key        ssh.PublicKey
	client     *http.Client
}

func (a *lentAgent) List() ([]*agent.Key, error) {
	return []*agent.Key{{Format: a.key.Type(), Blob: a.key.Marshal(), Comment: "lent by the gate"}}, nil
}

func (a *lentAgent) Sign(key ssh.PublicKey, data []byte) (*ssh.Signature, error) {
	return a.SignWithFlags(key, data, 0)
}

func (a *lentAgent) SignWithFlags(key ssh.PublicKey, data []byte, flags agent.SignatureFlags) (*ssh.Signature, error) {
	if !bytes.Equal(key.Marshal(), a.key.Marshal()) {
		return nil, errors.New("this agent signs with the gate's key alone")
	}
	req, err := http.NewRequest(http.MethodPost, fmt.Sprintf("%s?flags=%d", a.url, flags), bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+a.token)
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := a.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		// ssh-keygen says only that the agent refused; the gate's words go
		// where the engine's own lines go.
		fmt.Fprintf(os.Stderr, "the gate signed nothing: %s %s\n", resp.Status, strings.TrimSpace(string(body)))
		return nil, fmt.Errorf("the gate signed nothing: %s", resp.Status)
	}
	sig := new(ssh.Signature)
	if err := ssh.Unmarshal(body, sig); err != nil {
		return nil, err
	}
	return sig, nil
}

func (a *lentAgent) Add(agent.AddedKey) error       { return errLentAgent }
func (a *lentAgent) Remove(ssh.PublicKey) error     { return errLentAgent }
func (a *lentAgent) RemoveAll() error               { return errLentAgent }
func (a *lentAgent) Lock([]byte) error              { return errLentAgent }
func (a *lentAgent) Unlock([]byte) error            { return errLentAgent }
func (a *lentAgent) Signers() ([]ssh.Signer, error) { return nil, errLentAgent }
func (a *lentAgent) Extension(string, []byte) ([]byte, error) {
	return nil, agent.ErrExtensionUnsupported
}

// ServeSigner serves the lent agent on a socket in dir, until the answer's
// stop is called, and answers the socket's path.
func ServeSigner(dir, token string, s *Signer) (string, func(), error) {
	key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(s.Key))
	if err != nil {
		return "", nil, fmt.Errorf("the signer's key: %w", err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", nil, err
	}
	path := filepath.Join(dir, "agent.sock")
	_ = os.Remove(path)
	l, err := net.Listen("unix", path)
	if err != nil {
		return "", nil, err
	}
	a := &lentAgent{url: s.URL, token: token, key: key, client: &http.Client{Timeout: time.Minute}}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_ = agent.ServeAgent(a, c)
			}()
		}
	}()
	return path, func() { l.Close() }, nil
}
