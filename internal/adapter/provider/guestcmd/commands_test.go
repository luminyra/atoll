package guestcmd

import (
	"errors"
	"testing"

	"github.com/luminyra/isle"
)

func TestCommandResults(t *testing.T) {
	for _, reason := range []string{"timeout", "cancel", "full"} {
		s, err := parseCommandStatus([]byte("20\n21\n-1 " + reason + "\n"))
		if err != nil || s.Exit != -1 || s.Running || s.Started.Unix() != 20 || s.Finished.Unix() != 21 {
			t.Fatalf("%s: %+v %v", reason, s, err)
		}
	}
	for _, record := range []string{"", "20\nunknown", "21\n20\n0 normal", "20\n21\n0 full", "20\n21\n-1 normal"} {
		if _, err := parseCommandStatus([]byte(record)); !errors.Is(err, isle.ErrUnknown) {
			t.Fatalf("invalid record %q: %v", record, err)
		}
	}
}
