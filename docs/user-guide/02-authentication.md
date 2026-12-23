# Authentication

Reflect supports several authentication methods, including API key configuration through the TUI and multi-provider support via Relay.

---

## API Key Configuration

On first launch, Reflect opens the TUI where you can configure credentials. Press `/config` or `/autonomy` to open the configuration picker. Your API keys are stored in your OS keychain (macOS Keychain or Linux keyring), never in plain text or environment variables.

Reflect supports multiple providers:

| Provider | ID | Key |
|----------|----|-----|
| xAI Grok | `grok` | `XAI_API_KEY` |
| Anthropic Claude | `anthropic` | `ANTHROPIC_API_KEY` |
| OpenAI | `openai` | `OPENAI_API_KEY` |
| Google Gemini | `gemini` | `GEMINI_API_KEY` |
| OpenRouter | `openrouter` | `OPENROUTER_API_KEY` |
| Fireworks AI | `fireworks` | `FIREWORKS_API_KEY` |
| Ollama (local) | `ollama` | `OLLAMA_BASE_URL` (no API key) |

### Setting Up Credentials

```bash
# Run the TUI and use /config to set keys interactively
reflect

# Or save a key from the shell. Reflect asks for it and doesn't show it
reflect login anthropic

# In a script, it is read from standard input
printf '%s' "$KEY" | reflect login anthropic

# See which providers have a key
reflect credentials status
```

### Keys from the Environment

Reflect ignores provider keys in the environment, so a key you set for another
program doesn't pay for what Reflect does. Where there is no keychain, such as
in CI or a container, ask for them:

```bash
export OPENAI_API_KEY="sk-..."
reflect --env-keys -p "Summarize this repository"
```

`REFLECT_ENV_KEYS=1` does the same, for programs that start Reflect. A key from
the environment then comes before the one in the keychain.

Fireworks uses its OpenAI-compatible API; the default
base URL is `https://api.fireworks.ai/inference/v1`. See the official
[quickstart](https://docs.fireworks.ai/getting-started/quickstart),
[API reference](https://docs.fireworks.ai/api-reference/introduction), and
[models overview](https://docs.fireworks.ai/models/overview).

---

## Provider Configuration

Reflect uses Relay for provider routing, health checks, and retry logic. To configure providers:

```bash
# In the TUI, press /config to open provider settings
reflect

# Or validate readiness
reflect path
```

### Deployment-Aware Routing

For deployment-aware routing, set in the global `settings.json`
([where it is](05-configuration.md#settings-file); a project can't set it):

```json
{
  "deployment_routing": true
}
```

`deployment_routing` is a settings field only — there is no
`REFLECT_DEPLOYMENT_ROUTING` environment variable.

Reflect will route canonical model IDs through Relay's deployment catalog. Refresh the catalog with:

```
/refresh-model-catalog
```

---

## Credential Status

Check credential status at any time:

```bash
reflect credentials status
```

This lists the providers with a saved key, and keys in the environment that
are not used. `reflect preflight --live` also asks the chosen provider whether
it accepts the key.

---

## Multi-Provider Support

Reflect works with any LLM provider through Relay's adapter system:

| Provider | Status |
|----------|--------|
| Anthropic | Full support |
| OpenAI | Full support |
| Google Gemini | Full support |
| DeepSeek | Full support |
| Ollama (local) | Full support |
| OpenRouter | Full support |

Set the default provider and model with `/config`, or in a shell:

```bash
reflect config provider openai
reflect config model gpt-4o
```

---

## Where to Go Next

| Document | What You Will Learn |
|----------|-------------------|
| [Keyboard Shortcuts](03-keyboard-shortcuts.md) | Key bindings for the TUI |
| [Slash Commands](04-slash-commands.md) | Available `/` commands |
| [Configuration](05-configuration.md) | Settings |

---

© 2026 GrayCode AI. All rights reserved.
