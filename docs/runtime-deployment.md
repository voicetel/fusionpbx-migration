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
  --default-tz America/New_York \
  --state-file /srv/fusion/runtime-state.json
```

- `--config` is the `runtime.json` written by `fusion-migrate map --execute`.
  It has no passwords, but it holds the PINs callers enter: keep it `0600`.
  Reload it without downtime with `SIGHUP`
  (re-run `map --execute` after changing the migration, then `kill -HUP`).
- `--base-url` must be the public https URL VoiceML dials; every callback
  (`<Gather>`, `<Dial action>`, the voicemail transcription callback) is
  built from it. Terminate TLS at a reverse proxy, or pass `--tls-cert` /
  `--tls-key` and let the process serve TLS itself. It reads both files again
  every minute and on `SIGHUP`, so a renewed certificate needs no restart; the
  log says when a new one is in use, or why the files could not be. The user
  that runs `fusion-runtime` has to be able to read the renewed files.
- `--auth-token-file` holds the tenant API key VoiceML signs webhooks with;
  every request is verified (`X-Twilio-Signature`). Alternatively set
  `$FUSION_RUNTIME_AUTH_TOKEN`. `--insecure-skip-signature` exists for lab
  use only. After rotating the key, write the new one to the file and send
  `SIGHUP`: webhooks are refused (403) until then, so do both at once. A key
  from the environment needs a restart.
- `--default-tz <IANA zone>` is the zone of the old FreeSWITCH server. Pass it
  whenever the site has time conditions or conference rooms with a start or stop
  time. FreeSWITCH reads `date-time` (holidays) and `dst` attributes,
  `${strftime}` and those room times in the server's own zone, and FusionPBX
  converts holidays to it when saving. Opening hours follow the `timezone` that the
  dialplan sets, which FusionPBX writes when somebody saves the time zone
  setting; otherwise they follow the server's zone too. The setting itself is
  no guide: it is `UTC` on a new install and FreeSWITCH never reads it. The
  server's zone is not in the database. Find it on the
  FusionPBX host in the `Time zone` line of `timedatectl`, for example
  `America/New_York`; an abbreviation such as `EST` is refused or has no
  summer time. Without the flag the
  runtime uses each call's zone, or the time zone setting, and warns at start
  when a dialplan or conference center
  needs the server's zone; the migration report lists them.
- `--state-file` persists live operator state across restarts: call-flow
  (`*70`-style) and follow-me (`*21`) toggles, call forwarding and do not
  disturb set by phone, agents logged in and out, `*97` message status flags,
  the post-cutover voicemail index, and the voicemail PINs and greetings that
  users change in the `*97` advanced menu. Keep it on disk; without it a
  restart reverts all of this and forgets new voicemail messages. It holds
  PINs: keep it private, as `runtime.json`. To reset a forgotten PIN, stop
  `fusion-runtime` and take `password` out of the mailbox's entry under
  `mailboxes`; the migrated PIN is valid again. With the PostgreSQL store, see
  [Repairs in the store](#repairs-in-the-store).
- A voicemail message deleted in `*97` can no longer be reached by phone. For 30
  days its entry under `voicemail_index` still names the caller, the time and
  the recording, with the time of deletion in `deleted`. To bring it back, stop
  `fusion-runtime`, remove `deleted` from the entry and the message's key from
  `voicemail_messages`. The recording itself stays on VoiceML.
- Greetings recorded by phone are recordings of the VoiceML account. Deleting
  one there takes the greeting away from its mailbox.

Health endpoints: `GET /healthz` (liveness), `GET /readyz` (readiness —
answers 503 once shutdown has begun, so a load balancer drains it).

## Shared state: PostgreSQL store

By default per-call sessions live in the process's memory: a restart or
deploy drops every call that is mid-IVR or mid-dial, and only one instance
can serve a tenant. Two parties who are talking stay connected; the call ends
when the called party hangs up. `--store=postgres` moves sessions (and the
toggle/voicemail state) into PostgreSQL, which a FusionPBX site already runs:

```sh
fusion-runtime \
  --config /srv/fusion/runtime.json \
  --base-url https://fusion-rt.example.com \
  --auth-token-file /srv/fusion/secrets/api-key \
  --default-tz America/New_York \
  --store=postgres \
  --store-dsn "postgres://fusion_runtime:@127.0.0.1:5432/fusionpbx" \
  --store-tenant production
```

- The table `fusion_runtime_state` is created on first use; nothing else in
  the database is read or written. Grant the role CREATE on the schema (or
  create the table yourself and grant SELECT/INSERT/UPDATE/DELETE).
- `--store-tenant` scopes the rows when several runtimes share one database;
  the default is `fusion-runtime`. Sessions expire after
  5 idle hours and are swept every minute by every running instance.
- Moving from `--state-file`: keep the flag when you add `--store=postgres`. A
  store without state takes the file over at the start, voicemail index and
  PINs included, and the log says so; from then on the file is no longer used and
  the flag can go. Stop the old process first, so that nothing is
  written to the file afterwards. Without the flag the store starts empty:
  `*97` no longer lists the messages left since the cutover, and what users
  changed by phone is back to the migrated values. A store that has state is
  never overwritten; the log then says that the file is not used.
- Availability: run a second instance (another host or another port behind a
  load balancer) against the same store and tenant; both serve the same
  calls. A call's webhooks are handled one at a time, also across instances
  (an advisory lock), and each reads the call's state from the database.
  Settings changed by phone and new voicemail are applied one change at a
  time and are seen by every instance from its next webhook on. Update all
  instances to the same version: older ones overwrite each other's changes.
- Connections: up to 24 per tenant in each process. A transaction pooler
  (PgBouncer) in front has to support prepared statements, or add
  `default_query_exec_mode=exec` to the DSN.
- Failure mode: if PostgreSQL becomes unreachable at startup, the process
  refuses to start (fix the DSN). If it dies mid-run, calls continue on the
  in-memory path and a log line (`session store ... failed`) says so. Each
  instance then has only its own state; it tries the database again after
  10 seconds and sends the settings changed in between. Changes made during
  the outage are lost if the instance stops before that.

### Repairs in the store

With the store, the settings changed by phone and the voicemail index are one
`jsonb` row for each label. `fusion-runtime` can keep running: it reads a changed
row at the next webhook. Use your `--store-tenant` for `production`; with several
`--config` files the label is `<--store-tenant>.<config stem>`. A statement that
answers `UPDATE 0` found no such label; a wrong mailbox or key changes nothing and
still answers `UPDATE 1`.

Reset a forgotten PIN, so that the migrated one is valid again. The mailbox is the
`voicemail_uuid` of FusionPBX's `v_voicemails`, which `runtime.json` has as the
`uuid` of the entry in `voicemails`:

```sql
UPDATE fusion_runtime_state
SET state = state #- '{mailboxes,<mailbox uuid>,password}', updated_at = now()
WHERE tenant = 'production' AND scope = 'toggles';
```

Find a message deleted in the last 30 days, and bring it back as a new one:

```sql
SELECT m.key, m.value->>'box_uuid' AS mailbox, m.value->>'caller_number' AS caller,
       m.value->>'created' AS created, m.value->>'deleted' AS deleted
FROM fusion_runtime_state, jsonb_each(state->'voicemail_index') AS m
WHERE tenant = 'production' AND scope = 'toggles' AND m.value ? 'deleted';

UPDATE fusion_runtime_state
SET state = state #- '{voicemail_index,<key>,deleted}' #- '{voicemail_messages,<key>}',
    updated_at = now()
WHERE tenant = 'production' AND scope = 'toggles';
```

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
(each tenant's rows are scoped by its label, `<--store-tenant>.<config stem>`,
or `fusion-runtime.<config stem>` without the flag). The labels must differ:
with the store, two files of the same name in different directories are refused
at startup. Rename one, or run separate processes with their own
`--store-tenant`. A domain may be in one of the files only: the runtime refuses
to start with two that share one, and a reload that would take another tenant's
domain is refused and logged. Build a document for each account with
`fusion-migrate model --domain`. To move a domain between tenants, change both
files and send `SIGHUP`, twice if the log says the first one was refused.
`SIGHUP` reloads every tenant, configs and keys.

The state in the store is found by the label. Adding a second `--config` to a
runtime that used the store, or changing `--store-tenant` or a file's name,
therefore starts with an empty state. Stop the runtime and rename the rows
first, for example:

```sql
UPDATE fusion_runtime_state SET tenant = 'fusion-runtime.site-a' WHERE tenant = 'fusion-runtime';
```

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
  --default-tz America/New_York \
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
`FUSION_RUNTIME_STORE_DSN=postgres://...`. Put the zone of the old FusionPBX
server in `--default-tz`.

## Operating notes

- Sessions idle longer than 5 hours are swept; a call that has not sent a
  webhook in that window is over.
- `LiveSessions` (log line `swept N idle session(s); N live`) is the live
  call count; the `--max-sessions` ceiling answers webhooks with 503 +
  `Retry-After: 5` when hit.
- The runtime calls the VoiceML API itself for one thing: the new and saved
  messages of each mailbox, which light the phones' message-waiting lamps. It
  uses the tenant's API key from `--auth-token-file` and the API address, the
  account and the SIP domains that `map --execute` wrote into `runtime.json`;
  the host needs outgoing HTTPS. Counts go out when a message is left, heard or
  deleted, and all of them at a start. A failed report is logged once and tried
  again every minute. If the log says that VoiceML does not know a SIP domain,
  run `map --execute` again and reload. With `--insecure-skip-signature`, or a `runtime.json`
  from before this existed, the lamps are off and the log says so.
- Logs mask phone-number-like digit runs unless `--log-pii` is passed.
- The signature covers the public URL VoiceML dialed. A reverse proxy must
  not rewrite the path: if the runtime is mounted under a prefix, keep the
  prefix in `--base-url` (both the bare-origin and prefixed signature forms
  are accepted).
