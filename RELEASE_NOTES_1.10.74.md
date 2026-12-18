# 1.10.74 — Road history readiness

Coverage and parking now check the PostgreSQL read-only session and required columns independently. Concurrent checks share a result per pool and feature. Success expires after 45 seconds and failure after 5 seconds. Vehicle data is never cached by these checks. The parking query narrows its window projection. Passport and frequent endpoints also match the vehicle ID.

The installer preserves MYT_ROAD_HISTORY in the Companion .env. Unset defaults to readonly. Set off to disable both routes. Blank or unknown values disable them. Recreate the service after changing settings. Other SQL features are unaffected. No role, schema or pairing changes. Session defaults do not restrict the database role or grant upstream permission.

`GET /api/companion/v1/capabilities` → `road_history_status.coverage` / `parking` → `ready`, `disabled`, `read_only_required`, `permission_denied`, `schema_mismatch`, `timeout`, `unavailable`.
