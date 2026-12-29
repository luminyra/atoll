package dockernative

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/luminyra/isle"
	"github.com/luminyra/trans"
)

func TestEngineAnswer(t *testing.T) {
	reply := func(body io.Reader) engine {
		return engine{http: &http.Client{Transport: execHTTP(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(body)}, nil
		})}}
	}
	const version = "{\"Version\":\"28.0\",\"Other\":true}\n"
	var out struct{ Version string }
	call := func(r io.Reader) error {
		return reply(r).call(t.Context(), http.MethodGet, "/version", nil, nil, &out)
	}
	if err := call(strings.NewReader(version)); err != nil || out.Version != "28.0" {
		t.Fatalf("version: %+v, %v", out, err)
	}
	if err := call(strings.NewReader(version + "{}")); !errors.Is(err, isle.ErrUnknown) || !errors.Is(err, trans.ErrTrailingJSON) {
		t.Fatalf("second value: %v", err)
	}
	broken := io.MultiReader(strings.NewReader(version), iotest.ErrReader(io.ErrUnexpectedEOF))
	if err := call(broken); !errors.Is(err, isle.ErrUnknown) || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("incomplete response: %v", err)
	}
	progress := "{\"status\":\"fetching\"}\n{\"status\":\"done\"}\n"
	if err := reply(strings.NewReader(progress)).pull(t.Context(), "alpine"); err != nil {
		t.Fatalf("streamed progress: %v", err)
	}
}
