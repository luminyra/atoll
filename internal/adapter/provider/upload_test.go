package provider

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/luminyra/isle/opensandbox"
	osbdocker "github.com/luminyra/isle/opensandbox/docker"
)

// Both OpenSandbox modes use execd. Exercise the released provider and its
// multipart SDK against a protocol fixture; the real guest shell is exercised
// by the native Docker and Cube envd integration tests.
func TestOpenSandboxAtomicUpload(t *testing.T) {
	for _, mode := range []string{"opensandbox", "docker"} {
		t.Run(mode, func(t *testing.T) {
			const dst = "/work/hello"
			var mu sync.Mutex
			var steps []string
			var stage string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				switch {
				case strings.HasSuffix(r.URL.Path, "/command"):
					var req struct{ Command string }
					if e := json.NewDecoder(r.Body).Decode(&req); e != nil {
						t.Error(e)
					}
					if strings.Contains(req.Command, "mkdir -m 700") && strings.Contains(req.Command, dst) {
						steps = append(steps, "prepare")
					} else if stage != "" && strings.Contains(req.Command, path.Dir(stage)) && strings.Contains(req.Command, "size=4;") && strings.Contains(req.Command, "mv -fT") {
						steps = append(steps, "publish")
					} else {
						t.Errorf("unexpected command %q", req.Command)
					}
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprint(w, "data: {\"type\":\"execution_complete\",\"exit_code\":0}\n\n")
				case strings.HasSuffix(r.URL.Path, "/files/info"):
					stage = r.URL.Query().Get("path")
					if !strings.HasPrefix(stage, "/work/.atoll-upload-") || path.Base(stage) != "data" {
						t.Errorf("unexpected stage %q", stage)
					}
					http.NotFound(w, r)
				case strings.HasSuffix(r.URL.Path, "/files/upload"):
					parts, err := r.MultipartReader()
					if err != nil {
						t.Error(err)
						return
					}
					for {
						part, err := parts.NextPart()
						if err == io.EOF {
							break
						}
						if err != nil {
							t.Error(err)
							return
						}
						switch part.FormName() {
						case "metadata":
							var meta struct{ Path string }
							if e := json.NewDecoder(part).Decode(&meta); e != nil || meta.Path != stage || stage == "" {
								t.Errorf("metadata %q: %v", meta.Path, e)
							}
						case "file":
							b, e := io.ReadAll(part)
							if string(b) != "body" || e != nil {
								t.Errorf("file %q: %v", b, e)
							}
							steps = append(steps, "transfer")
						}
					}
				default:
					t.Error(r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			remote, err := opensandbox.New(srv.URL, "test", "owner")
			if err != nil {
				t.Fatal(err)
			}
			var backend Backend = remote
			if mode == "docker" {
				p, err := osbdocker.New(osbdocker.Config{Owner: "owner"})
				if err != nil {
					t.Fatal(err)
				}
				p.Agents = remote.Agents
				backend = p
			}
			if err := New(backend).Upload(t.Context(), "box", dst, strings.NewReader("body")); err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(steps, []string{"prepare", "transfer", "publish"}) {
				t.Fatal(steps)
			}
		})
	}
}
