# 1.10.82 — Matching a charging session across addresses

The authenticated vehicle status response adds an optional `session_rate_source` for clients that sync per-session prices across local and remote URLs. The server stores no prices. Older clients can ignore this field. Without private storage, clients can continue matching by endpoint.

Keep `session-rate-source.v1` in the private state directory across upgrades. It is specific to a deployment and its configured database host, port and name. Do not copy it to another database. No database migration, credential change or new endpoint is required.
