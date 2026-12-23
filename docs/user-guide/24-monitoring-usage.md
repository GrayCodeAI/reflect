# Monitoring and Usage

Reflect tracks token usage, costs, and session activity for monitoring and
debugging.

---

## Usage Tracking

Token usage is tracked per session and aggregated.

### View Usage

```text
/usage          # alias for /cost
/cost
```

From the shell:

```bash
reflect stats
reflect doctor    # full health report
```

Usage shows:

- Input/output tokens per model
- Total cost estimate
- Session count

The estimate uses the prices in the model catalog. Input that a Claude model
reads from its prompt cache is priced at Anthropic's lower rate for that. The
catalog doesn't have this rate for other providers, so Reflect counts their
cached input at the full price and the real cost can be lower. A model without
a known price is marked as such.

---

## Telemetry (Opt-In)

Reflect does **not** send telemetry by default. OpenTelemetry export is opt-in
and goes to the OTLP endpoint you configure — there is no GrayCode-operated
telemetry collector and no CLI flag to toggle it.

### Enable

```bash
export REFLECT_ENABLE_TELEMETRY=1
export OTEL_EXPORTER_OTLP_ENDPOINT=https://collector.example.com:4318
export OTEL_EXPORTER_OTLP_HEADERS="Authorization=Bearer <token>"   # optional
reflect
```

`OTEL_EXPORTER_OTLP_ENDPOINT` alone does not enable export; both the
`REFLECT_ENABLE_TELEMETRY=1` opt-in and an endpoint are required.

### Disable

Unset the variable, or set it to anything other than `1`:

```bash
unset REFLECT_ENABLE_TELEMETRY
```

### Log Export

Log export additionally requires an OTLP logs endpoint:

```bash
export OTEL_EXPORTER_OTLP_LOGS_ENDPOINT=https://collector.example.com:4318
```

---

## Session Metrics

Per-session metrics include:

- Turn count
- Tool call count
- Token totals
- Duration

Use `/status` for the current session summary and `/cost` for token and cost
detail. `/metrics` prints the collected metrics for the session.

---

## Hosted Control Plane

An optional hosted control plane (GrayCode Cloud) can aggregate organization
usage and budgets when you connect Reflect to it. Local usage tracking works
without it. See [Authentication](02-authentication.md) for connection details.

---

© 2026 GrayCode AI. All rights reserved.
