# Running fusion-runtime in production

fusion-runtime is the webhook service that interprets a migrated FusionPBX
configuration per call. This document covers how to deploy it: process
shape, persistence, multiple tenants on one host, and what to watch.

## Process shape

One binary, one listen address, one public base URL:

```sh
fusion-runtime \
  --config /srv/fusion/runtime.json \
  --base-url https://fusion-rt.example.com \
  --auth-token-file /srv/fusion/secrets/api-key \
  --state-file /srv/fusion/state.json
```

- `--config` is the credential-free `runtime.json` written by
  `fusion-migrate map --execute`. Reload it without downtime with `SIGHUP`
  (re-run `map --execute` after changing the migration, then `kill -HUP`).
- `--base-url` must be the public https URL VoiceML dials; every callback
  (`<Gather>`, `<Dial action>`, the voicemail transcription callback) is
  built from it. Terminate TLS at a reverse proxy, or pass `--tls-cert` /
  `--tls-key` and let the process serve TLS itself.
- `--auth-token-file` holds the tenant API key VoiceML signs webhooks with;
  every request is verified (`X-Twilio-Signature`). Alternatively set
  `$FUSION_RUNTIME_AUTH_TOKEN`. `--insecure-skip-signature` exists for lab
  use only.
- `--state-file` persists live operator state across restarts: call-flow
  (`*70`-style) and follow-me (`*21`) toggles, call forwarding and do not
  disturb set by phone, `*97` message status flags
  and the post-cutover voicemail index. Keep it on disk; without it a
  restart reverts toggles and forgets new voicemail messages.

Health endpoints: `GET /healthz` (liveness), `GET /readyz` (readiness —
answers 503 once shutdown has begun, so a load balancer drains it).

## Shared state: PostgreSQL store

By default per-call sessions live in the process's memory: a restart or
deploy drops every call that is mid-IVR or mid-dial, and only one instance
can serve a tenant. `--store=postgres` moves sessions (and the toggle/voicemail
state) into PostgreSQL, which a FusionPBX site already runs:

```sh
fusion-runtime \
  --config /srv/fusion/runtime.json \
  --base-url https://fusion-rt.example.com \
  --auth-token-file /srv/fusion/secrets/api-key \
  --store=postgres \
  --store-dsn "postgres://fusion_runtime:@127.0.0.1:5432/fusionpbx" \
  --store-tenant production
```

- The table `fusion_runtime_state` is created on first use; nothing else in
  the database is read or written. Grant the role CREATE on the schema (or
  create the table yourself and grant SELECT/INSERT/UPDATE/DELETE).
- `--store-tenant` scopes the rows when several runtimes share one database;
  the default derives from the `--config` file name. Sessions expire after
  4 idle hours and are swept every minute by every running instance.
- Availability: run a second instance (another host or another port behind a
  load balancer) against the same store and tenant; both serve the same
  calls. Webhooks for one call are last-writer-wins on the shared state —
  the platform delivers a call's webhooks in practice one at a time, so
  this is not hit in normal operation.
- Failure mode: if PostgreSQL becomes unreachable at startup, the process
  refuses to start (fix the DSN). If it dies mid-run, calls continue on the
  in-memory path and a log line (`session store ... failed`) says so; state
  written since the failure is process-local until the store returns.

## Several tenants on one process

Repeat `--config` (and `--auth-token-file`, paired by order) to serve
several migrated sites from one process; each webhook is routed by the
domain UUID in its path to the tenant whose document holds that domain and
verified against that tenant's key:

```sh
fusion-runtime \
  --base-url https://fusion-rt.example.com \
  --config /srv/fusion/site-a.json --auth-token-file /srv/fusion/secrets/a \
  --config /srv/fusion/site-b.json --auth-token-file /srv/fusion/secrets/b \
  --store=postgres --store-dsn ... 
```

With more than one `--config`, `--state-file` is refused — use the store
(each tenant's rows are scoped by its derived label, `<--store-tenant>.<config
stem>`). `SIGHUP` reloads every tenant.

## systemd unit

```ini
[Unit]
Description=fusion-runtime (migrated FusionPBX dialplans on VoiceML)
After=network-online.target postgresql.service
Wants=network-online.target

[Service]
User=fusion-runtime
ExecStart=/usr/local/bin/fusion-runtime \
  --config /srv/fusion/runtime.json \
  --base-url https://fusion-rt.example.com \
  --auth-token-file /srv/fusion/secrets/api-key \
  --store=postgres
EnvironmentFile=/srv/fusion/secrets/store.env
ExecReload=/bin/kill -HUP $MAINPID
Restart=on-failure
RestartSec=2
# Webhooks carry caller data and PINs; do not run wide open.
NoNewPrivileges=yes
ProtectSystem=strict
ReadWritePaths=/srv/fusion
LimitNOFILE=8192

[Install]
WantedBy=multi-user.target
```

with `/srv/fusion/secrets/store.env` (0600) holding
`FUSION_RUNTIME_STORE_DSN=postgres://...`.

## Operating notes

- Sessions idle longer than 4 hours are swept; a call that has not sent a
  webhook in that window is over.
- `LiveSessions` (log line `swept N idle session(s); N live`) is the live
  call count; the `-max-sessions` ceiling answers webhooks with 503 +
  `Retry-After: 5` when hit.
- Logs mask phone-number-like digit runs unless `--log-pii` is passed.
- The signature covers the public URL VoiceML dialed. A reverse proxy must
  not rewrite the path: if the runtime is mounted under a prefix, keep the
  prefix in `--base-url` (both the bare-origin and prefixed signature forms
  are accepted).
