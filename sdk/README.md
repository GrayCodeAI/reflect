# Reflect Go SDK

Import `github.com/GrayCodeAI/reflect/sdk` to launch the Reflect binary as a child process. The SDK uses Reflect's ACP interface over standard input and output. Go, [Python](./python/README.md) and [TypeScript](./typescript/README.md) clients all use the same session store as the CLI.

```go
ctx := context.Background()
client, err := sdk.Launch(ctx, sdk.Options{Profile: "offline"})
if err != nil {
    return err
}
defer client.Close()

id, err := client.NewSession(ctx, workspace)
if err != nil {
    return err
}
turn, err := client.Enqueue(ctx, id, "Summarize the change")
if err != nil {
    return err
}
result, err := turn.Wait(ctx)
if err != nil {
    return err
}
fmt.Println(result.Output)
```

The offline model returns a diagnostic response. Use your configured inference profile for coding tasks. Set `Executable` to use a specific Reflect build. Supply `Presets` and `Patches` to select its plugins. Code-capable profiles use Reflect's folder trust settings when opening or changing a workspace.

Use `Prompt` for synchronous text, `PromptContent` for structured input, and `Enqueue` for ordered work within one session. Each session accepts one active turn and up to 64 waiting prompts. Set `MaxQueuedPrompts` to change the limit. `Enqueue` returns `ErrQueueFull` when all waiting slots are occupied. Canceling a waiting turn frees its slot. Independent sessions can run concurrently. `Update` receives live notifications in order. Keep this callback brief. `Approve` and `Answer` handle reverse requests. A missing approval callback denies the tool call.

`ListSessions` finds durable conversations. `Status` returns the current mode, workspace and message count. `SetWorkspace` rebinds an idle session's tools and prompt. `Events` pages through its journal using the previous page's `Next` cursor. `WatchEvents` waits up to 30 seconds for the next page, so interfaces can follow committed events from a saved cursor. The journal includes model-visible context, which can contain private workspace content.

`FollowEvents(ctx, id, after, limit)` replays the journal strictly after the saved sequence,
then waits for new commits. Save each event's `Seq` after processing it. On restart, load
the session and pass that cursor back to `FollowEvents`. This works even when the
consumer stopped partway through a page.

```go
for ev, err := range client.FollowEvents(ctx, id, lastProcessed, 64) {
    if err != nil {
        return err
    }
    if err := processAndCheckpoint(ev, ev.Seq); err != nil {
        return err
    }
}
```

A loop break stops that reader. Canceling its context yields the context error. Releasing
the session stops its followers, and closing the client stops all its followers. A transport
failure surfaces as an error so the application can reconnect with its checkpoint.

`ReleaseSession` makes an idle session available to another process. `Close` shuts down the child process. A fresh client can call `LoadSession` with the saved ID and continue from the same structured conversation, last workspace and work mode. Status also lists running background agent tasks tracked by that session. Each entry
contains its execution ID, current state and known task mode. Completed tasks and
foreground delegates have no entry in the active list.

The new process selects the model and backend through its current profile and overrides. The load result and live status report that active model.

Run `make test-sdk` at the repository root to build Reflect and exercise all three SDKs with the offline model.
