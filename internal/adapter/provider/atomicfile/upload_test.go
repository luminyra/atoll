package atomicfile

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/luminyra/isle"
)

func TestTransferCannotPublishEarly(t *testing.T) {
	for _, mode := range []string{"early success", "canceled", "lost prepare", "lost publish"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var sent, published, cleaned bool
			run := func(c context.Context, id, cmd string) (string, error) {
				switch {
				case strings.Contains(cmd, prepare):
					if mode == "lost prepare" {
						return "", isle.ErrUnknown
					}
				case strings.Contains(cmd, publish):
					published = true
					if mode == "lost publish" {
						return "", isle.ErrUnknown
					}
				case strings.HasSuffix(cmd, "rmdir \"$stage\""):
					cleaned = true
					if c.Err() != nil {
						t.Error("cleanup inherited cancellation")
					}
				default:
					t.Fatalf("unexpected command %q", cmd)
				}
				return "", nil
			}
			send := func(c context.Context, id, dst string, r io.Reader) error {
				sent = true
				if !strings.HasPrefix(dst, "/dir/.atoll-upload-") || !strings.HasSuffix(dst, "/data") {
					t.Fatal(dst)
				}
				if mode == "early success" {
					return nil
				}
				_, err := io.Copy(io.Discard, r)
				if mode == "canceled" {
					cancel()
				}
				return err
			}
			err := Replace(ctx, "one", "/dir/out", strings.NewReader("old or new"), run, send)
			want := isle.ErrUnknown
			if mode == "canceled" {
				want = context.Canceled
			}
			if !errors.Is(err, want) || !cleaned || sent != (mode != "lost prepare") || published != (mode == "lost publish") {
				t.Fatalf("sent=%t published=%t cleaned=%t err=%v", sent, published, cleaned, err)
			}
		})
	}
}
