package desk

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
)

// partSize is how much of a file one range read takes.
const partSize = 256 << 10

// rangeReader reads a product's file a part at a time, by range, and keeps
// the parts it read: an Office file names its label in a few kilobytes, at
// any size.
type rangeReader struct {
	ctx    context.Context
	target string
	send   func(*http.Request) (*http.Response, error)
	size   int64
	parts  map[int64][]byte
	// failed says why a part could not be read.
	failed string
}

func (r *rangeReader) ReadAt(p []byte, off int64) (int, error) {
	n := 0
	for n < len(p) && off+int64(n) < r.size {
		at := off + int64(n)
		part, err := r.part(at / partSize)
		if err != nil {
			return n, err
		}
		from := at % partSize
		if from >= int64(len(part)) {
			return n, io.ErrUnexpectedEOF
		}
		n += copy(p[n:], part[from:])
	}
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func (r *rangeReader) part(i int64) ([]byte, error) {
	if b, ok := r.parts[i]; ok {
		return b, nil
	}
	last := min((i+1)*partSize, r.size) - 1
	resp, err := rangeOf(r.ctx, r.target, fmt.Sprintf("bytes=%d-%d", i*partSize, last), r.send)
	if err != nil {
		r.failed = firstLine(err.Error())
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent {
		r.failed = fmt.Sprintf("%d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
		return nil, fmt.Errorf("a part of the file: %s", r.failed)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, partSize))
	if err != nil {
		r.failed = firstLine(err.Error())
		return nil, err
	}
	r.parts[i] = b
	return b, nil
}

func rangeOf(ctx context.Context, target, span string, send func(*http.Request) (*http.Response, error)) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "*/*")
	req.Header.Set("Range", span)
	return send(req)
}

// partsOf is a product's file to read parts of. A product that answers
// ranges is read by them; one that sends the whole file has it kept on
// disk until done. why says what stopped it.
func partsOf(ctx context.Context, target string, send func(*http.Request) (*http.Response, error)) (at io.ReaderAt, size int64, done func(), why string) {
	resp, err := rangeOf(ctx, target, fmt.Sprintf("bytes=0-%d", partSize-1), send)
	if err != nil {
		return nil, 0, nil, firstLine(err.Error())
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusPartialContent:
		_, total, _ := strings.Cut(resp.Header.Get("Content-Range"), "/")
		size, err := strconv.ParseInt(total, 10, 64)
		if err != nil {
			return nil, 0, nil, "the product did not say how large it is"
		}
		first, err := io.ReadAll(io.LimitReader(resp.Body, partSize))
		if err != nil {
			return nil, 0, nil, firstLine(err.Error())
		}
		return &rangeReader{ctx: ctx, target: target, send: send, size: size, parts: map[int64][]byte{0: first}}, size, func() {}, ""
	case resp.StatusCode >= 300:
		return nil, 0, nil, fmt.Sprintf("%d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
	}
	f, size, err := spool(resp.Body)
	if err != nil {
		return nil, 0, nil, firstLine(err.Error())
	}
	return f, size, func() { unspool(f) }, ""
}

// errTooLarge is a file past MaxFile.
var errTooLarge = fmt.Errorf("the file is larger than %d MB", MaxFile>>20)

// spool keeps a file on Graft's own disk while a call is made, so its
// bytes are never all in memory.
func spool(body io.Reader) (*os.File, int64, error) {
	f, err := os.CreateTemp("", "file-")
	if err != nil {
		return nil, 0, err
	}
	n, err := io.Copy(f, io.LimitReader(body, MaxFile+1))
	if err == nil && n > MaxFile {
		err = errTooLarge
	}
	if err != nil {
		unspool(f)
		return nil, 0, err
	}
	return f, n, nil
}

func unspool(f *os.File) {
	_ = f.Close()
	_ = os.Remove(f.Name())
}
