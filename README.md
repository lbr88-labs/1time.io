# 1time.io Fork

Minimal self-hosted secret handoff for text and files.

This fork keeps the upstream crypto and backend model, but strips the frontend down to the core flow and publishes its own pinned GHCR images.

Original project: [shingrus/1time](https://github.com/shingrus/1time)

## What This Fork Changes

- The create flow is a single-page React/Vite app at `/`
- File sharing is off by default. When enabled on the backend and in the web build, the create flow offers a file mode.
- `/secure-file-sharing/` and `/share-password-securely/` are compatibility entrypoints only
- Link creation does not auto-copy to the clipboard
- Senders can optionally enable recipient-open notifications with a separate audit link
- Audit-enabled shares can be opened more than once to reduce mail-scanner burns
- Live share mode relays a secret once, end-to-end encrypted over a WebSocket, from the sender's open tab to a reader the sender approves after comparing a 4-word code; nothing is stored on the server (see `docs/live-share-design.md`)
- The GitHub workflow publishes fork-owned images to:
  - `ghcr.io/<owner>/1time-backend`
  - `ghcr.io/<owner>/1time-web`
- Deployment is intended to use pinned image digests, not mutable upstream `latest`

## Current Routes

- `/`
  Creates a text secret or live share, or a file share when file sharing is enabled.
- `/v/#<randomKey><id>`
  Opens a text secret.
- `/f/#<randomKey><id>`
  Opens a file share when file sharing is enabled.
- `/a/#<kindPrefix><auditRandomKey><id>`
  Opens the creator-only audit log for a share.
- `/l/#<linkKey><roomId>`
  Joins a live share. The sender's tab must still be open.
- `/secure-file-sharing/`
  Compatibility route. The SPA opens file mode if enabled, and text mode otherwise.
- `/share-password-securely/`
  Compatibility route. The SPA normalizes this back to `/` and opens text mode.

## Security Model

- Encryption happens in the browser with AES-256-GCM and HKDF-SHA256.
- The server stores ciphertext and a hash-based proof-of-knowledge, not plaintext.
- The decryption key stays in the URL fragment (`#`) and is not sent to the server.
- Audit-enabled shares use a separate audit secret and creator-only audit URL.
- Recipients see a warning before reveal/download when sender notification is enabled.
- Audit-enabled shares can record reveal/download time, derived country/network details, browser, and outcome for the sender.
- Text and file secrets are deleted after their allowed successful opens are exhausted or when they expire.
- The app does not automatically overwrite the user clipboard when a link is created.

## Known Gaps

- The audit log currently records successful reveals/downloads and wrong-key attempts, not passive page visits.
- Privacy impact is higher when sender notifications are enabled, so deployment and user-facing policy should be reviewed carefully.

The audit feature details are documented in [docs/creator-audit-design.md](docs/creator-audit-design.md).

## Repo Commands

Run these from the repository root.

```bash
# Frontend dev server
npm run dev

# Frontend production build
npm run build

# Frontend tests
npm run test

# Backend tests
npm run test:backend
```

The root `npm` commands bootstrap frontend dependencies automatically.

## Local Development Stack

To build the full app from source with Docker:

```bash
APP_HOSTNAME=127.0.0.1 REAL_IP_FROM= docker compose -f docker-compose.dev.yml up -d --build
```

That starts:

- `redis`
- `backend`
- `web`

Default local URL:

```text
http://127.0.0.1:8080
```

To develop with file sharing, set `FILE_SHARING_ENABLED=true` on the same command. Compose uses it for both the backend and the frontend build. For a frontend build outside Docker, use `VITE_FILE_SHARING_ENABLED=true`.

## Image Publishing

The GitHub Actions workflow in [.github/workflows/docker-publish.yml](.github/workflows/docker-publish.yml) publishes:

- `ghcr.io/<owner>/1time-backend`
- `ghcr.io/<owner>/1time-web`

Tag behavior:

- Push to `main`: publishes `sha-<12>`, `main`, and `latest`
- Push tag `v*`: publishes `sha-<12>`, the version tag, and `latest`

The workflow builds multi-arch images for `linux/amd64` and `linux/arm64`. The published web images have file sharing disabled.

## Deployment

This repo contains a digest-pinned deployment compose file in [docker-compose.yml](docker-compose.yml).

```bash
cp .env.example .env
# set APP_HOSTNAME, BACKEND_IMAGE, WEB_IMAGE
docker compose up -d
```

Set `APP_PORT` to change the host port (default `8080`) or `DATA_DIR` to change where Compose stores Redis snapshots (default `./data`). Pin `BACKEND_IMAGE` and `WEB_IMAGE` to exact digests from your own GHCR packages.

### Backend environment

| Variable | Purpose |
|---|---|
| `REDIS_URL` | Optional `redis://` or `rediss://` connection URL with optional username, password and database. Takes precedence over `REDISHOST`, `REDISUSER`, `REDISPASS` and `REDIS_TLS`. Inject credentials from a secret store, not from a committed file. |
| `REDISHOST` | Redis or Valkey `host:port` when `REDIS_URL` is unset. |
| `REDISUSER` / `REDISPASS` | Optional ACL username and password when `REDIS_URL` is unset. |
| `REDIS_TLS` | Set to `true` to use TLS when `REDIS_URL` is unset; defaults to `false`. TLS verifies the server certificate using system roots and requires TLS 1.2 or newer. |
| `REDIS_TLS_SERVER_NAME` | Optional TLS server name to use instead of the Redis endpoint hostname when verifying its certificate. |
| `FILE_SHARING_ENABLED` | Only `true` enables file upload, download and metadata endpoints. When disabled, they return 404 and `FILE_STORAGE_DIR` is not required. |
| `FILE_STORAGE_DIR` | Writable directory for encrypted uploads when file sharing is enabled. The backend image defaults to `/var/lib/1time/files` and runs as UID/GID `10001`. |
| `DEBUG` | Only `true` enables debug logs. Leave unset in production. |

### Web environment

| Variable | Purpose |
|---|---|
| `APP_HOSTNAME` | Accepted public hostname, without a scheme or port. The web image defaults to `1time.io`; set it at runtime, not at build time. |
| `BACKEND_UPSTREAM` | Backend `host:port` (default `backend:8080`). For a backend sidecar in the same ECS task, use its loopback address and port. |
| `REAL_IP_FROM` | Comma- or whitespace-separated trusted proxy CIDRs (default `10.0.0.0/8,172.16.0.0/12,192.168.0.0/16`). Use only your edge proxy subnets in production. Set it empty to trust no forwarding headers for a direct deployment. |

For file sharing with prebuilt Compose, first build and publish your own web image using `docker build -f Dockerfile.web --build-arg FILE_SHARING_ENABLED=true -t <image> .`. Pin that image as `WEB_IMAGE` and set `FILE_SHARING_ENABLED=true` for the backend. Compose now stores uploads in the separate `file_storage` volume: when upgrading an existing file-enabled install, copy the contents of the old `${DATA_DIR}/files` into the new volume and set ownership to `10001:10001` before starting the new backend.

### Production

- Configure the load balancer's health check to `GET /api/healthz`. It returns `200 {"status":"ok"}` if Valkey responds to a PING within one second, or `503 {"status":"unavailable"}` otherwise. nginx accepts the probe even when the Host is the task IP.
- Terminate HTTPS at the edge, restrict direct access to nginx and keep the backend private. For an ALB, allow inbound traffic to nginx only from the ALB's security group and keep `X-Forwarded-For` processing in append mode. The TLS-terminating edge should set `X-Forwarded-Proto`, not pass through a client-supplied value.
- In production, leave file sharing disabled and block `/api/saveFile`, `/api/getFile` and `/api/fileInfo` at the WAF so disabled uploads cannot consume resources at nginx.
- Use TLS and authentication for ElastiCache Valkey. Set `maxmemory-policy=noeviction` so existing secrets are not evicted to make room for writes. Alarm on `DatabaseMemoryUsagePercentage` before the limit and monitor write failures; when memory is full, new writes fail. The Compose Redis services use `noeviction` with a 256 MiB budget.
- ElastiCache and Redis snapshots retain encrypted secrets, verifiers and audit metadata past their expiry or deletion in the live store. Disable automatic ElastiCache snapshots for this ephemeral service (`SnapshotRetentionLimit=0`), restrict manual snapshots and encrypt storage at rest.
- Run one backend task for Live Share. Rooms exist only in that process, and restarting it closes all active rooms. Sender and reader may land on different tasks if the service scales out or a rolling deployment overlaps tasks.

## Build Notes

- The deployment frontend is static output served by nginx from `frontend/dist`.
- The web image build happens in [Dockerfile.web](Dockerfile.web).
- The backend binary build happens in [Dockerfile.backend](Dockerfile.backend).
- `make build` still produces:
  - `bin/1time-api`
  - `frontend/dist`

## Sender Notifications

Sender notifications are opt-in per share.

When enabled:

- the sender gets a second audit URL
- the recipient sees a warning before revealing or downloading the secret
- the sender audit page shows past opens, country/network hints, and wrong-key attempts
- the audit page can also be watched live from the link-result screen after sending

Because the current recipient links keep the secret id in the fragment, the system logs actual reveal/download actions, not passive page visits. That avoids exposing the allowed-open count to recipients while still making preview-bot burns less likely.

## License

[MIT](LICENSE)
