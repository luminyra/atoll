# atoll/sdk

The Go SDK of [atoll](https://github.com/luminyra/atoll): sandboxes, their commands and their files. It needs the standard library alone.

```sh
go get github.com/luminyra/atoll/sdk/go@latest
```

```go
import atoll "github.com/luminyra/atoll/sdk/go"
```

| To | Use |
|---|---|
| Connect | `New(Config{URL, Token})`; `Token` fits the `Token` method of ward/sdk's `MachineTokens` |
| See what there is | `Client.Templates`, `Client.Sandboxes` |
| List active leases | `Client.ActiveSandboxes` (Atoll v0.12.0 or later). The server excludes ended leases before the 100-item limit. |
| Get a sandbox, or one again by its ID | `Client.Create`, which waits until it runs; `Client.Sandbox` |
| Measure the running work container | `Sandbox.Stats` returns CPU percent (nil while warming up), working-set bytes, CPU and memory limits, PIDs and cumulative block I/O. It excludes the network sidecar. |
| Keep it, end it | `Sandbox.Extend`, `Sandbox.Stop` |
| Run a command, or get one again by its ID | `Sandbox.Start`, `Sandbox.Command` |
| Follow it | `Command.Stream`, a reader of its output; `Command.Wait`, `Command.Result`, `Command.Cancel` |
| Move files | `Sandbox.Upload`, `Download`, `Files`, `RealPath`, `Remove` |
| Open what a program there serves | `Sandbox.Preview` returns a link for a browser. Use `ListPreviews` for the edge mode and list, `Previews` for just the list and `ClosePreview` to revoke a link. |
| Tell errors apart | `errors.Is` with `ErrLimit`, `ErrStale`, `ErrDenied`, `ErrNotFound`, `ErrInvalid`, `ErrUnauthenticated`, `ErrUnavailable` |

Calls are repeated for a minute, `Config.Retry`, while atoll does not answer. Creations and starts carry an idempotency key, so a repeated one does nothing twice. Give `Order.Key` or `Run.Key` to repeat one from another process, after a crash of yours. A `Create` that is canceled stops its sandbox, but not with an `Order.Key`, since another process may use that sandbox. Uploads are not repeated. Atoll streams to a private staging directory beside the destination and atomically replaces the file after the complete transfer. Readers see either complete version. An interrupted or oversized transfer keeps the previous contents. If the reply to the final rename is lost, download the file to determine the outcome. Older servers without atomic upload support may leave a partial file after interruption.

A command goes on when its client does not. Keep the IDs of the sandbox and the command, and the position in the output, to pick it up again.

Never put secrets into the environment, commands or files of a sandbox: whatever runs there can read them.

`Client.Templates` reports the matching rules and the injected `Credential.Header` and `Credential.Scheme`. An empty header means Authorization. An empty scheme uses the whole configured value. Secret values stay on the server.

`Preview.Mode` and `PreviewList.Mode` report `integrated`, `standalone` or `disabled`, or an empty string with older servers. `ListPreviews` retains the mode even for an empty list. Only creation returns a URL. Keep it private, as anyone holding it can open the preview until it expires.

## List active leases

This method needs SDK v0.3.0 or later. With SDK v0.2.0, call `GET /v1/leases?active=true`
and check for `active_only: true` in the JSON response.

With an authenticated client, this returns queued, starting, running or stopping
sandboxes for the caller. A result of 100 may omit older active leases.

```go
leases, err := client.ActiveSandboxes(ctx)
if err != nil {
    return err
}
for _, lease := range leases {
    fmt.Println(lease.ID, lease.State)
}
```

If the server does not confirm the filter, `errors.Is(err, errors.ErrUnsupported)`
is true. Upgrade the server in that case. Filtering `Client.Sandboxes` locally
can miss a long-lived sandbox behind 100 newer ended leases.
