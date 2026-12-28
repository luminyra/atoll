package dockernative

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/luminyra/isle"
)

func execTestFrame(stream byte, data string) []byte {
	b := make([]byte, 8)
	b[0] = stream
	binary.BigEndian.PutUint32(b[4:], uint32(len(data)))
	return append(b, data...)
}
func TestExecStreamFrames(t *testing.T) {
	frames := append(execTestFrame(1, "stdout"), execTestFrame(2, "stderr")...)
	var out, errout bytes.Buffer
	if err := copyExecOutput(bytes.NewReader(frames), &out, &errout); err != nil || out.String() != "stdout" || errout.String() != "stderr" {
		t.Fatalf("%q %q %v", out.String(), errout.String(), err)
	}
	corrupt := execTestFrame(1, "")
	corrupt[2] = 1
	for _, b := range [][]byte{frames[:2], frames[:9], execTestFrame(3, "daemon error"), corrupt} {
		if err := copyExecOutput(bytes.NewReader(b), io.Discard, io.Discard); !errors.Is(err, isle.ErrUnknown) {
			t.Fatal(err)
		}
	}
	const cap = 7
	budget := cap
	a, b := execBuffer{left: &budget}, execBuffer{left: &budget}
	if err := copyExecOutput(bytes.NewReader(frames), &a, &b); !errors.Is(err, isle.ErrTooLarge) || a.b.Len()+b.b.Len() != cap {
		t.Fatalf("%d + %d bytes %v", a.b.Len(), b.b.Len(), err)
	}
}

type execHTTP func(*http.Request) (*http.Response, error)

func (f execHTTP) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestExecExitWaitsForPublication(t *testing.T) {
	id := strings.Repeat("a", 64)
	n := 0
	p := &Provider{engine: engine{http: &http.Client{Transport: execHTTP(func(r *http.Request) (*http.Response, error) {
		n++
		if r.URL.Path != api+"/exec/"+id+"/json" {
			t.Fatal(r.URL)
		}
		b := "{\"Running\":true,\"ExitCode\":null}"
		if n > 1 {
			b = "{\"Running\":false,\"ExitCode\":7}"
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(b)), Header: make(http.Header)}, nil
	})}}}
	code, err := p.execExit(t.Context(), id)
	if err != nil || code != 7 || n != 2 {
		t.Fatalf("code %d after %d inspections: %v", code, n, err)
	}
}
