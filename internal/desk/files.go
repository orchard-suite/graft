package desk

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
)

// A tool that acts as the person carries a file each way, the way a hub
// tool does: `file` sends one as the call's body, and `save` takes the
// answer as a file. A file in a person's store keeps two rules, which are
// the save's own and no template's (VAN-5028 point 4):
//
//   - It carries the version stamp it read. A save names `stamp`, sent as
//     If-Match, so the product refuses it once the file changed; a save
//     that names none makes a new file and never writes over one
//     (If-None-Match: *).
//   - It keeps the file's label. A save over an Office file whose label
//     differs from the one the file has now is refused before it is sent:
//     Sprout never sets or removes a label.
//
// The product's refusal is read by its status, never its words: 412 is a
// file that changed since it was read, and 423 one open somewhere.

// personFile is what a call to a person's product sends and takes as a file.
type personFile struct {
	// sent is the file the call sends as its body, if any.
	sent *sentFile
	// save says the answer is a file.
	save bool
	// stamp is the version stamp the file was read at.
	stamp string
}

// filesOf reads a call's file inputs. why says what is wrong with them.
func filesOf(inputs map[string]any, body []byte) (personFile, string) {
	var f personFile
	sent, why := fileSent(inputs["file"])
	if why != "" {
		return f, why
	}
	if sent != nil && body != nil {
		return f, "a call sends a body or a file, never both"
	}
	f.sent = sent
	f.save = inputs["save"] != nil && inputs["save"] != "" && inputs["save"] != false
	f.stamp, _ = inputs["stamp"].(string)
	f.stamp = strings.TrimSpace(f.stamp)
	if f.stamp != "" && f.sent == nil {
		return f, "stamp is the version a file was read at, sent with the file that saves over it"
	}
	return f, ""
}

// stampSave sets the header that holds a save to the version it read.
func (f personFile) stampSave(req *http.Request) {
	if f.sent == nil {
		return
	}
	if f.stamp != "" {
		req.Header.Set("If-Match", f.stamp)
		return
	}
	req.Header.Set("If-None-Match", "*")
}

// labelChange says how a save would change the label of the file it
// writes over, read from the product as it is now; empty, it keeps it.
func (f personFile) labelChange(ctx context.Context, target string, send func(*http.Request) (*http.Response, error)) (string, error) {
	if f.sent == nil || f.stamp == "" {
		return "", nil
	}
	return labelChange(ctx, bytes.NewReader(f.sent.data), int64(len(f.sent.data)), target, send)
}

// labelChange is the label rule for a file's bytes, wherever they are
// kept: of the file as it is now, only the parts that name its label are
// read, so a large file is never read whole to save over it.
func labelChange(ctx context.Context, sent io.ReaderAt, size int64, target string, send func(*http.Request) (*http.Response, error)) (string, error) {
	next, office := officeLabels(sent, size)
	if !office {
		return "", nil
	}
	now, nowSize, done, why := partsOf(ctx, target, send)
	if why != "" {
		return "the file could not be read to check its label: " + why, nil
	}
	defer done()
	was, isOffice := officeLabels(now, nowSize)
	if parts, ok := now.(*rangeReader); ok && parts.failed != "" {
		return "the file could not be read to check its label: " + parts.failed, nil
	}
	if !isOffice || slices.Equal(was, next) {
		return "", nil
	}
	return fmt.Sprintf("the save would change the file's label from %s to %s. Keep the label as the file has it: a save never sets or removes one", labelWords(was), labelWords(next)), nil
}

func labelWords(ids []string) string {
	if len(ids) == 0 {
		return "none"
	}
	return strings.Join(ids, ", ")
}

// officeLabels are the labels an Office file names in its custom
// properties, each by its id, sorted; office says the bytes are an Office
// file at all.
func officeLabels(data io.ReaderAt, size int64) (ids []string, office bool) {
	z, err := zip.NewReader(data, size)
	if err != nil {
		return nil, false
	}
	var custom *zip.File
	for _, f := range z.File {
		office = office || f.Name == "[Content_Types].xml"
		if f.Name == "docProps/custom.xml" {
			custom = f
		}
	}
	if !office || custom == nil {
		return nil, office
	}
	r, err := custom.Open()
	if err != nil {
		return nil, true
	}
	defer r.Close()
	var props struct {
		Property []struct {
			Name  string `xml:"name,attr"`
			Value struct {
				Text string `xml:",chardata"`
			} `xml:",any"`
		} `xml:"property"`
	}
	if xml.NewDecoder(io.LimitReader(r, 1<<20)).Decode(&props) != nil {
		return nil, true
	}
	for _, p := range props.Property {
		id, on := strings.CutPrefix(p.Name, "MSIP_Label_")
		id, on = strings.CutSuffix(id, "_Enabled")
		if on && strings.EqualFold(strings.TrimSpace(p.Value.Text), "true") && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids, true
}

// refusedFile is the product's refusal of a file's save, by its status.
func refusedFile(status int) (string, bool) {
	switch status {
	case http.StatusPreconditionFailed:
		return "the file changed since it was read, or a new file's name is taken. Read it again, and save over the version you read", true
	case http.StatusLocked:
		return "the file is open somewhere, so it cannot be saved over now. Tell the person: a change to a file open in its app is made there", true
	}
	return "", false
}

// answerFile is a product's answer taken as a file, for the caller to
// keep: the agent reads its size and type, never its bytes.
func answerFile(res *ToolResult, status int, kind string, raw []byte, truncated bool) {
	if truncated {
		res.State, res.Text, res.Truncated = "failed", fmt.Sprintf("the answer is larger than %d MB, so it was not taken", MaxToolFile>>20), false
		return
	}
	res.File = &ToolFile{Type: kind, Data: base64.StdEncoding.EncodeToString(raw)}
	res.Text = fmt.Sprintf("%d %s\n%d bytes of %s", status, http.StatusText(status), len(raw), kind)
}
