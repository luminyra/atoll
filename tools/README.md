# atoll/tools

Tools that let a [keel](https://github.com/luminyra/keel) agent work in an [atoll](https://github.com/luminyra/atoll) sandbox: Bash, BashOutput, KillShell, Read, Write, Edit, Glob, Grep and Preview. The agent runs outside; only its commands and files go in.

```sh
go get github.com/luminyra/atoll/tools@latest
```

```go
box, err := client.Create(ctx, atoll.Order{Template: "python"})
agent := &keel.Agent{Model: model, Tools: tools.All(tools.Options{Sandbox: box}), Dir: "/work"}
```

- `Agent.Dir` is a directory **of the sandbox**, and must exist when a command runs. An upload makes it.
- Names and arguments are those of `keel/tools`, so rules such as `Bash(npm run *)`, `Read(.env)` and `Edit(src/**)` hold. They hold for a symbolic link and for the file it leads to: before each call the sandbox is asked where a path leads, which needs `readlink` in its image, and the call uses that file. Deny and ask rules also hold by the real path when the working directory is a link itself: `Read(//work/.env)` stops `.env` in `/home`, a link to `/work`. Allow rules name files as they are reached from the working directory. This keeps an agent from a denied file by mistake or through a link in a repository. It does not stop code in the sandbox, which can read the file itself or lie about the path. An agent takes these tools or keel's own, not both.
- No command counts as harmless by itself: in the default mode, each needs a rule or an approval. Inside a sandbox of its own, `ModeBypass` may be what you want.
- Background shells have atoll's command IDs, so a session that is resumed still finds them. They end after `Options.BackgroundTimeout`, an hour by default.
- When atoll cannot be reached, the model reads only that the service is not available. `Options.OnError` gets the error itself, with atoll's address in it; without it, `slog` does.
- Glob and Grep leave out `.git`, what `.gitignore` files exclude, and files that a `Read` rule denies. They need `find`, `stat`, `head`, `tr` and `grep` in the image, which Alpine and Debian have. A search runs commands, one search at a time, so it takes one of those that the sandbox runs at once (`commands.limit`). From 200,000 files on it says that it did not see all.
- `tools.Preview` is not part of `tools.All`: add it for sandboxes whose template has `previews = true`. It makes a link to a program in the sandbox. A person approves each one, even in `ModeBypass`, and no rule allows it for good; `plan` and `dontAsk` deny it. The link is in the conversation, so whoever reads that can open it until it expires.
- Read takes text up to 10 MiB, and PNG, JPEG, GIF and WebP images up to 5 MiB, which the model must be able to see. Write and Edit want a file read first, and notice when it changed since.
