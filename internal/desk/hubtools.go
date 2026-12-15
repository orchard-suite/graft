package desk

import (
	"encoding/base64"
	"errors"
	"fmt"
)

// A workspace job works the hub's items as its template's own agent
// (GRF-5012). Its token reaches each workspace the template is installed
// in, and only the gate holds it. Every call names the run's install and
// the hub's run, and
// the hub narrows the token to that install's workspace; before the run
// starts, Graft asks the hub what the token reaches for the install and
// runs nothing unless it is that workspace alone. An act the hub refuses
// is kept, and the same act asked again in the run is refused by the gate
// without reaching the hub.

// ErrNotConfined is a hub that does not confine a job's agent to its
// install's workspace.
var ErrNotConfined = errors.New("the hub does not confine the job's agent to its install's workspace")

// MaxToolFile is the largest file a hub tool's call carries either way.
const MaxToolFile = 10 << 20

// sentFile is a file a call sends as its body.
type sentFile struct {
	data []byte
	kind string
}

// fileSent is the file a call's `file` input carries, as the sandbox's
// command packs it: its bytes in base64 and its content type, at most 10
// MB. why says what is wrong with it; no file is nil.
func fileSent(in any) (*sentFile, string) {
	if in == nil || in == "" {
		return nil, ""
	}
	f, ok := in.(map[string]any)
	if !ok {
		return nil, "file is a file on the sandbox's disk, its bytes in base64 under data, with its content type"
	}
	text, _ := f["data"].(string)
	data, err := base64.StdEncoding.DecodeString(text)
	if err != nil || len(data) == 0 {
		return nil, "the file is empty or could not be read"
	}
	if len(data) > MaxToolFile {
		return nil, fmt.Sprintf("the file is larger than %d MB", MaxToolFile>>20)
	}
	kind, _ := f["type"].(string)
	if kind == "" {
		kind = "application/octet-stream"
	}
	return &sentFile{data: data, kind: kind}, ""
}
