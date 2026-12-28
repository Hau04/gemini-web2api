# Amazon Quick (Claude) via AWS Quick sidecar

`gemini-web2api` can serve **Amazon Quick (Claude)** models alongside Gemini
from the same OpenAI-compatible `/v1` endpoint, by routing `aws-quick/*`
model IDs to the standalone [`magpie-aws-quick`](https://github.com/httpdone/magpie-aws-quick)
proxy as a sidecar. No AWS Quick protocol code is duplicated here — the
sidecar handles OAuth, the bidirectional WebSocket / event-stream protocol,
thread reuse and tool bridging.

## Important limitation: 30-day AWS session expiry

Amazon Quick's `refresh_token` / session has a **~30-day server-side maximum
lifetime**. The sidecar auto-refreshes the short-lived `id_token` from the
`refresh_token`, but once AWS revokes the session after ~30 days, **no client
can renew it** — you must sign in to Amazon Quick once again. This is an AWS
server-side limit (see [magpie-aws-quick#77](https://github.com/httpdone/magpie-aws-quick/issues/77)),
not something this gateway or any integration can bypass.

## Setup

1. **Get the sidecar.** Either:
   - Download `aws-quick-sidecar-*.zip` from the `latest` release (built by
     the **AWS Quick Sidecar** GitHub workflow), or
   - `npm pack magpie-aws-quick` / `npm install magpie-aws-quick`, which ships
     `bin/serve.mjs` and `lib/`.

2. **Sign in once.** From the sidecar folder:
   ```bash
   node bin/serve.mjs
   ```
   Then follow magpie-aws-quick's sign-in flow (Browser OAuth or local
   credentials). With Browser OAuth the Quick desktop app does **not** need to
   stay open; only this small Node proxy process runs.

3. **Enable routing in `config.json`:**
   ```json
   {
     "aws_quick_proxy_url": "http://127.0.0.1:3426/v1",
     "aws_quick_proxy_token": "",
     "aws_quick_model_prefix": "aws-quick/",
     "aws_quick_models": []
   }
   ```
   - `aws_quick_proxy_url`: base URL of the sidecar (empty = disabled).
   - `aws_quick_proxy_token`: optional `PROXY_TOKEN` of the sidecar.
   - `aws_quick_model_prefix`: model ID prefix that selects the sidecar
     (default `aws-quick/`); the prefix is stripped before forwarding.
   - `aws_quick_models`: optional explicit model list; when empty, the gateway
     discovers models from the sidecar's `/v1/models` (falling back to
     `fast`, `balanced`, `smart`, `advanced`).

4. **Use it.** Request model `aws-quick/smart` (or `aws-quick/fast`,
   `aws-quick/balanced`, `aws-quick/advanced`) from any OpenAI-compatible client
   pointing at this gateway. `GET /v1/models` lists them with the prefix, and
   `GET /v1/models/aws-quick/smart` returns a descriptor. Streaming SSE is
   passed through verbatim, and `x-magpie-session` / `x-quick-scope` headers
   are forwarded for thread affinity.

## Docker / NAS

Run the sidecar as a second service next to `gemini-web2api`, sharing the loopback
or a Docker network, then set `aws_quick_proxy_url` to that service's URL
(e.g. `http://aws-quick-sidecar:3426/v1`). Node >= 22 is required by the sidecar;
the Go `gemini-web2api` binary itself stays a single static binary and works
unchanged whether or not the sidecar is enabled.

## Notes

- Only `/v1/chat/completions` and `/v1/models` are routed. `/v1/responses` and
  `/v1beta/*` remain Gemini-only.
- This gateway's `api_keys`, bridge pacing and cookie/XSRF logic do **not** apply
  to `aws-quick/*` requests; authentication to the sidecar uses its own
  `PROXY_TOKEN` if configured.
