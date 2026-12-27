# atoll/sdk

The Go SDK of [atoll](https://github.com/luminyra/atoll): sandboxes, their commands and their files. It needs the standard library alone.

```sh
go get github.com/luminyra/atoll/sdk@latest
```

```go
import atoll "github.com/luminyra/atoll/sdk"
```

| To | Use |
|---|---|
| Connect | `New(Config{URL, Token})`; `Token` fits the `Token` method of ward/sdk's `MachineTokens` |
| See what there is | `Client.Templates`, `Client.Sandboxes` |
| Get a sandbox, or one again by its ID | `Client.Create`, which waits until it runs; `Client.Sandbox` |
| Measure the running work container | `Sandbox.Stats` returns CPU percent (nil while warming up), working-set bytes, CPU and memory limits, PIDs and cumulative block I/O. It excludes the network sidecar. |
| Keep it, end it | `Sandbox.Extend`, `Sandbox.Stop` |
| Run a command, or get one again by its ID | `Sandbox.Start`, `Sandbox.Command` |
| Follow it | `Command.Stream`, a reader of its output; `Command.Wait`, `Command.Result`, `Command.Cancel` |
| Move files | `Sandbox.Upload`, `Download`, `Files`, `RealPath`, `Remove` |
| Open what a program there serves | `Sandbox.Preview` returns a link for a browser; `Previews`, `ClosePreview` |
| Tell errors apart | `errors.Is` with `ErrLimit`, `ErrStale`, `ErrDenied`, `ErrNotFound`, `ErrInvalid`, `ErrUnauthenticated`, `ErrUnavailable` |

Calls are repeated for a minute, `Config.Retry`, while atoll does not answer. Creations and starts carry an idempotency key, so a repeated one does nothing twice. Give `Order.Key` or `Run.Key` to repeat one from another process, after a crash of yours. A `Create` that is canceled stops its sandbox, but not with an `Order.Key`, since another process may use that sandbox. Uploads are not repeated.

A command goes on when its client does not. Keep the IDs of the sandbox and the command, and the position in the output, to pick it up again.

Never put secrets into the environment, commands or files of a sandbox: whatever runs there can read them.
