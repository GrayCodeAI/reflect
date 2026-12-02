# Run WASI programs with Reflect tools

The `program.wasm` plugin adds the `RunCode` tool to a coding session. A program can call selected Reflect tools, process their results in guest memory, and return a single answer on standard output. Each invocation starts a fresh wasm32 instance with WASI Preview 1.

## Enable the program tool

Save this profile patch as `program.json`.

```json
{
  "plugins": [
    {
      "id": "program",
      "plugin": "program.wasm",
      "config": {"tools": ["Read"], "max_calls": 8}
    }
  ]
}
```

Run `reflect --patch program.json plugin tree` to inspect the selection. Start a session with `reflect --patch program.json`. Choose the primary names of tools already available to that session. Nested calls use its ordinary permission checks, work mode and limits. The default program slot is `program.off`.

## Run the example guest

The repository includes a small guest that reads a tool request from stdin, calls the tool once, and writes the returned JSON to stdout. From the repository root, this command prints the exact `RunCode` arguments for reading `README.md`.

```sh
python3 - <<'PY'
import json
from pathlib import Path

module = Path("testdata/program/invoke.b64").read_text().strip()
print(json.dumps({
    "module": module,
    "input": {"name": "Read", "arguments": {"path": "README.md"}}
}))
PY
```

Supply these arguments to `RunCode` in the configured session. A successful read returns `{"output":"…file contents…","failed":false}`. A permission denial reaches the guest as `{"output":"…reason…","failed":true}`. Guest code can inspect this flag before making its next call. [Example guest](../../testdata/program/invoke.b64)

## Guest interface

Export linear memory as `memory` and a WASI command entry point as `_start`. The optional `input` field arrives as JSON on stdin and defaults to `null`. Write the program's final result to stdout. To call Reflect, import these functions.

```wat
(import "reflect" "call" (func $call (param i32 i32) (result i32)))
(import "reflect" "read_result" (func $read_result (param i32 i32) (result i32)))
```

1. Store a UTF-8 JSON object with `name` and `arguments` in guest memory. Call `call(pointer, byte_length)` to dispatch it and receive the response length in bytes.
2. Reserve that many bytes and call `read_result(destination, capacity)`. It copies the most recent response and returns the number of bytes written. A second read copies the same response. A subsequent `call` replaces it.
3. Decode the response and decide what to return on stdout. An unbound tool name, malformed request, invalid memory range or exhausted call limit terminates the program. Reflect runs each program invocation once. Earlier completed tool actions can persist if a later call fails.

The guest has no direct host filesystem, environment or network access. Use a bound Reflect tool for an operation that needs workspace access. An invocation accepts up to 4 MiB of decoded module bytes and 1 MiB of JSON input. It has up to 64 MiB of linear memory, 1 MiB of stdout and a 30-second execution deadline. Caller cancellation or an earlier caller deadline interrupts the guest. The default nested call budget is 32. Set `max_calls` from 1 to 128 to change it.
