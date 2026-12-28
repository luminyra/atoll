package dockernative

import (
	"errors"
	"testing"

	"github.com/luminyra/isle"
)

func TestNativeCommandArguments(t *testing.T) {
	p, err := New(Config{Owner: "commands-test"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if _, err = p.Start(ctx, "id", isle.Command{}); !errors.Is(err, isle.ErrInvalid) {
		t.Fatal(err)
	}
	if _, err = p.Output(ctx, "id", "name", 0, (32<<20)+1); !errors.Is(err, isle.ErrTooLarge) {
		t.Fatal(err)
	}
	if _, err = p.Output(ctx, "id", "name", -1, 2); !errors.Is(err, isle.ErrInvalid) {
		t.Fatal(err)
	}
	if err = p.Cancel(ctx, "id", "../bad"); !errors.Is(err, isle.ErrInvalid) {
		t.Fatal(err)
	}
}
