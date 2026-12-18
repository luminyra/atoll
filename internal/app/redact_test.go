package app

import (
	"errors"
	"strings"
	"testing"

	"github.com/luminyra/cask"
)

func TestRedactKeepsCauseWithoutSecrets(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  Config
		err  string
	}{
		{"url", Config{Database: cask.PoolConfig{URL: "postgres://u:s3cr%21t@db/atoll"}}, `cannot parse "postgres://u:s3cr%21t@db/atoll": relation missing`},
		{"escaped", Config{Database: cask.PoolConfig{URL: "postgres://u:s3cr%21t@db/atoll"}}, "auth failed for s3cr!t: relation missing"},
		{"password", Config{Database: cask.PoolConfig{URL: "postgres://u@db/atoll", Password: "s3cr!t"}}, "bad password s3cr!t: relation missing"},
		{"keyword", Config{Database: cask.PoolConfig{URL: "host=db user=u password=s3cr!t"}}, "parse host=db password=s3cr!t: relation missing"},
		{"provider", Config{ProviderKey: "s3cr!t"}, "provider rejected key s3cr!t: relation missing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := redact("cannot start", errors.New(tc.err), tc.cfg).Error()
			if strings.Contains(got, "s3cr") || !strings.HasPrefix(got, "cannot start: ") || !strings.Contains(got, "relation missing") {
				t.Fatal(got)
			}
		})
	}
}
