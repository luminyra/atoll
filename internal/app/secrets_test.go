package app

import (
	"context"
	"io"
	"testing"

	"github.com/luminyra/codec/toml"
	"github.com/luminyra/conf/conftest"
)

// No secret of the configuration shows in the log or in an error, whether it
// is right, malformed or of the wrong type.
func TestHidesSecrets(t *testing.T) {
	noVars := func(string) (string, bool) { return "", false }
	conftest.HidesSecrets(t, conftest.Secrets[Config]{
		Program: Program(noVars, io.Discard),
		Encode:  toml.Marshal,
		Config: `
addr = "127.0.0.1:0"
internal.addr = "127.0.0.1:0"
ward_origin = "http://127.0.0.1:1"
backend_id = "eu"
provider = "opensandbox"
provider_key = "sandbox-token"
origin = "http://127.0.0.1:1"
users = "internal"
network.hosts = ["11.0.0.7"]
auth = { issuer = "https://ward.test", apps = ["shop"] }
database.url = "postgres://atoll:hunter2@127.0.0.1:1/atoll"
ward.events = { enabled = true, nats.url = "nats://nats:hunter2@127.0.0.1:1" }
ward.webhook = { secrets = ["whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw"], app_secrets.shop = ["whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw"] }
`,
		Run: func(ctx context.Context, args []string, out io.Writer) error {
			return Run(ctx, args, Options{Log: out, Lookup: noVars})
		},
	})
}
