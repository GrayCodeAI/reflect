# Custom Models

Reflect connects to custom model endpoints through Relay for alternative providers, self-hosted models, and overriding built-in settings.

---

## Supported Providers

Reflect works with any LLM provider. Built-in support includes:

| Provider | ID | Key |
|----------|-----|-----|
| xAI Grok | `grok` | `XAI_API_KEY` |
| Anthropic Claude | `anthropic` | `ANTHROPIC_API_KEY` |
| OpenAI | `openai` | `OPENAI_API_KEY` |
| Google Gemini | `gemini` | `GEMINI_API_KEY` |
| DeepSeek | `deepseek` | `DEEPSEEK_API_KEY` |
| Ollama (local) | `ollama` | `OLLAMA_BASE_URL` |

---

## Selecting a Model

### CLI Flag

```bash
reflect -m gpt-4o -p "Hello"
```

### Slash Command

In the TUI:

```
/model gpt-4o
/model claude-3-5-sonnet
```

### Default

```bash
reflect config provider openai
reflect config model gpt-4o
```

In the TUI, `/config` does the same.

---

## Custom Providers

Reflect can use any server with an OpenAI-compatible interface. Add it to the
global `settings.json` ([where it is](05-configuration.md#settings-file)):

```json
{
  "custom_providers": [
    {
      "name": "my-server",
      "base_url": "https://models.example.com/v1",
      "api_key_env": "MY_SERVER_KEY",
      "model": "my-model",
      "tools": true
    }
  ]
}
```

| Field | Meaning |
|-------|---------|
| `name` | Name of the provider, for `--provider` and `/config` |
| `base_url` | Address up to and including `/v1` |
| `api_key_env` | Name under which the key is saved. Leave it out for a server without a key |
| `model` | Model to use when none is chosen |
| `tools` | `false` if the model can't call tools. Reflect then only chats with it |

There is no field for the key itself, since keys don't belong in settings. Save
it in the keychain, or see [keys from the
environment](02-authentication.md#keys-from-the-environment):

```bash
reflect login my-server      # asks for the key
reflect --provider my-server --model my-model
```

What you send to a custom provider goes to no other provider, even when the
server doesn't answer.

---

## Local Models

Ollama is built in and needs no key and no settings:

```bash
ollama serve
ollama pull qwen3-coder
reflect --provider ollama --model qwen3-coder
```

Set `OLLAMA_BASE_URL` if it runs elsewhere. Other local servers, such as
llama.cpp, LM Studio or vLLM, are custom providers without `api_key_env`:

```json
{
  "custom_providers": [
    { "name": "llama", "base_url": "http://localhost:8080/v1", "model": "local" }
  ]
}
```

---

## Deployment-Aware Routing

Enable deployment-aware routing to use Relay's model catalog by setting
`deployment_routing` in settings (it is not an environment variable):

```json
{
  "deployment_routing": true
}
```

Refresh the catalog:

```
/refresh-model-catalog
```

---

## Where to Go Next

| Document | What You Will Learn |
|----------|-------------------|
| [Project Rules](12-project-rules.md) | AGENTS.md configuration |
| [Memory](13-memory.md) | Cross-session memory |

---

© 2026 GrayCode AI. All rights reserved.