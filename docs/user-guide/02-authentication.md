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
# Verify credential status
reflect credentials status

# Run the TUI and use /config to set keys interactively
reflect
```

### Environment Variables (Fallback)

For CI/CD or headless environments, you can set API keys as environment variables. These serve as fallback when no keychain entry exists:

```bash
export XAI_API_KEY="xai-..."
reflect
```

Fireworks uses its OpenAI-compatible API. Set `FIREWORKS_API_KEY`; the default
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

For deployment-aware routing, set in the global `~/.reflect/settings.json`
(the project `.reflect/settings.json` copy is stripped on load):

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

## OIDC (Customer SSO)

Authenticate developers through your own Identity Provider (IdP) — such as Okta, Azure AD, or Auth0 — instead of a single vendor.

### Configure via Settings

```json
// .reflect/settings.json
{
  "oidc": {
    "issuer": "https://acme.okta.com",
    "client_id": "0oa1b2c3d4e5f6g7h8i9"
  }
}
```

Reflect discovers endpoints via `{issuer}/.well-known/openid-configuration`, opens the IdP login page, and stores tokens in the keychain. Tokens auto-refresh silently via the stored `refresh_token`.

### Required Scopes

- `openid`
- `profile`
- `email`
- `offline_access` (enables silent token refresh)

---

## Credential Status

Check credential status at any time:

```bash
reflect credentials status
```

This verifies keychain entries and validates Relay's provider status.

---

## Credential Precedence

Reflect resolves credentials in this order:

1. **Per-model configuration** — set via `/config` or settings
2. **Keychain entry** — obtained through TUI configuration
3. **Environment variable** — fallback (e.g., `XAI_API_KEY`)

During a session, the active method handles all refreshes.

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

Any provider can be set as default in your settings:

```json
{
  "default_provider": "openai",
  "default_model": "gpt-4o"
}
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
