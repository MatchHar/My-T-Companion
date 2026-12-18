# Deployment and API field guide

[English](guide.md) · [简体中文](guide.zh-Hans.md) · [繁體中文](guide.zh-Hant.md)

## Before you install

Follow the verified release instructions in the README. Keep the previous archive, configuration and data volume backup. Review the license of each dependency and the terms of your TeslaMate version before deployment. The MIT file covers this repository only.

[README](../README.md) · [Docker Compose](../docker-compose.snippet.yml) · [Caddy](../Caddyfile.snippet) · [Security](../SECURITY.md)

```mermaid
flowchart LR
  A[My T] -->|HTTPS| B[Owner gateway]
  B -->|/api/companion/v1/| C[Companion]
  C -->|Read only| D[(TeslaMate PostgreSQL)]
  M[MQTT] -->|Optional| C
  C --> V[(Local events and state)]
  C -->|Paired notifications| R[Relay] --> P[APNs]
```

Use the Docker Compose settings shipped with the same release. Keep PostgreSQL private, retain the read-only session setting and restrict database privileges. Only the authenticated owner route goes through the owner gateway. The optional guest service has a separate trust boundary.

## Check each boundary

On the Docker host, check the process and database connection. A 200 response checks connectivity only. A 503 indicates that the database ping failed. Keep this port on loopback.

```sh
curl -fsS http://127.0.0.1:8083/api/healthz
```

Through the HTTPS gateway, an anonymous request must be denied. With owner authentication, verify the service and enabled capabilities before requesting history. Use your existing authenticated client. Keep credentials out of URLs, screenshots and issues.

```http
GET /api/companion/v1/capabilities HTTP/1.1
Host: example.invalid
```

## Read a parking interval

Example with a synthetic car ID. The interval includes the start and excludes the end. Follow the cursor with unchanged filters. Zero is valid. Preserve missing readings as gaps. The time belongs to the recorded position.

```http
GET /api/companion/v1/cars/1/parking-temperature-history?from=2026-01-01T00:00:00Z&to=2026-01-02T00:00:00Z&limit=100 HTTP/1.1
Host: example.invalid
```

[Temperature](parking-temperature-history.md) · [TPMS](tire-pressure-history.md) · [Owner routes](../owner_api.go) · [Home locations](../home_locations.go)

## Troubleshooting and rollback

- 401 or 403 → check owner authentication. 404 → check proxy routing and release version.
- Missing parking samples → compare stored positions and time zones. A sleeping vehicle may have no samples.
- No home suggestions → check for completed positive-energy sessions in the past 90 days. Fast charging is filtered. Confirm each location before use.
- History works but notifications fail → check MQTT, phone pairing and per-device preferences separately.
- For rollback, restore the previous verified release and matching configuration and volume backup. Repeat both checks. Leave TeslaMate history intact.

[Support](../SUPPORT.md) · [Data lifecycle](../DATA_LIFECYCLE.md)
