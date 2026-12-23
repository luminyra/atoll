# atoll/tools

Tools that let a [keel](https://github.com/luminyra/keel) agent work in an [atoll](https://github.com/luminyra/atoll) sandbox: Bash, BashOutput, KillShell, Read, Write and Edit. The agent runs outside; only its commands and files go in.

```sh
go get github.com/luminyra/atoll/tools@latest
```

```go
box, err := client.Create(ctx, atoll.Order{Template: "python"})
agent := &keel.Agent{Model: model, Tools: tools.All(tools.Options{Sandbox: box}), Dir: "/work"}
```

- `Agent.Dir` is a directory **of the sandbox**, and must exist when a command runs. An upload makes it.
- Names and arguments are those of `keel/tools`, so rules such as `Bash(npm run *)`, `Read(.env)` and `Edit(src/**)` hold. An agent takes these tools or keel's own, not both.
- No command counts as harmless by itself: in the default mode, each needs a rule or an approval. Inside a sandbox of its own, `ModeBypass` may be what you want.
- Background shells have atoll's command IDs, so a session that is resumed still finds them. They end after `Options.BackgroundTimeout`, an hour by default.
- Read takes text up to 10 MiB, and no images. Write and Edit want a file read first, and notice when it changed since.
