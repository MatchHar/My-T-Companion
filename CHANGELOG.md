# 1.10.82 — Matching a charging session across addresses

The authenticated vehicle status response adds an optional `session_rate_source` for clients that sync per-session prices across local and remote URLs. The server stores no prices. Older clients can ignore this field. Without private storage, clients can continue matching by endpoint.

Keep `session-rate-source.v1` in the private state directory across upgrades. It is specific to a deployment and its configured database host, port and name. Do not copy it to another database. No database migration, credential change or new endpoint is required.

# 1.10.81 — Place labels and mileage gaps

Owner visit history now includes optional city, street and venue labels where recorded. A gap of more than 100 metres between consecutive odometer readings flags an arrival for review. Parking and fuel labels are distinct. The original address is preserved. Older clients can ignore these fields. No new endpoints, database migrations, role changes or pairing changes. [VISITS.md](VISITS.md)

# 1.10.80 — Navigation history and visit evidence

The owner can request paginated, read-only drive boundaries and navigation observations. A matching destination can corroborate a short stop. The app keeps the recorded location separate and can correct the inferred place. The new local archive defaults to enabled, retains up to 20,000 legs per car and follows the parking retention period. Set `VISIT_HISTORY_ENABLED=false` to disable it. No database schema, role or device pairing changes. See [data handling](VISITS.md).

# 1.10.79 — Trip totals and charge reporting

Road summaries count completed trips and report known distances and open drives separately. Live routes remain available. Authenticated diagnostics flag missing samples and later drives without closing sessions. Charging cards distinguish a confirmed target from an unknown limit. No schema, permission or pairing changes.

# 1.10.78 — Charging venue recovery and service diagnostics

Companion waits for late charging network data before applying fallback rules to a pending charging start. An eligible phone whose card was skipped can start on the next valid update for the same session. The authenticated service_health option reports database access, MQTT state, service-level charging push status and superseded open charges. Recent acceptance does not guarantee delivery. No pairing, database schema or role changes. The optional scripts/check-history-access.sql is read-only.

# 1.10.77 — TeslaMate 4.6 and charging cards

Authenticated car status accepts include=capacity_baseline to read usable_kwh_new for one enabled car (10–200 kWh). Missing or unsupported settings yield null. Older apps ignore this value. Charging cards respect per-device venue preferences on supporting clients. Legacy clients retain their switch. Tested installation progress across multiple MQTT updates. No schema, role or pairing changes.

# 1.10.76 — Directional drive frequency

Road coverage adds optional `direction_heat` counts aligned to polyline endpoints. Each trip is counted once per ~50 m grid cell and heading sector. Zero means insufficient evidence. These estimates do not identify lanes or elevation. Existing heat and database permissions are unchanged.

# 1.10.75 — Short parking stops

Add `short_stops=1` to road-parking summary and detail requests to include brief stops. A recorded door opening is evidence of a stop, not proof of an occupant leaving. Nearby completed gaps of 60–299 seconds without that evidence are marked inferred. Older clients retain the five-minute filter. No new database permissions or schema changes.

# 1.10.74 — Road history readiness

Coverage and parking now check the PostgreSQL read-only session and required columns independently. Concurrent checks share a result per pool and feature. Success expires after 45 seconds and failure after 5 seconds. Vehicle data is never cached by these checks. The parking query narrows its window projection. Passport and frequent endpoints also match the vehicle ID.

The installer preserves MYT_ROAD_HISTORY in the Companion .env. Unset defaults to readonly. Set off to disable both routes. Blank or unknown values disable them. Recreate the service after changing settings. Other SQL features are unaffected. No role, schema or pairing changes. Session defaults do not restrict the database role or grant upstream permission.

`GET /api/companion/v1/capabilities` → `road_history_status.coverage` / `parking` → `ready`, `disabled`, `read_only_required`, `permission_denied`, `schema_mismatch`, `timeout`, `unavailable`.

# 1.10.73 — Home charging locations

Owner-only home-locations lookup provides geofences and recent non-fast charging candidates. Configurable 50–500 m radius for new points. Existing points default to 100 m. No schema changes or vehicle commands.

# 1.10.72 — Charging alerts and device pairing

Set charging alerts independently for home, Superchargers and other stations. Estimates require fresh samples. Selected home coordinates and geofence names stay on the Companion and are excluded from relay messages. Removing a phone clears its queue and requires explicit re-enrollment. Requires a compatible app and relay. No vehicle commands or database migration.

# 1.10.71 — Parking temperature history

- Add an owner-authenticated, read-only history endpoint for cabin and outside
  temperature values already saved in TeslaMate `positions`. Preserve record
  timestamps, missing values and sleep gaps; never wake, sample, interpolate,
  or migrate the database. Distinguish unavailable and unsupported history from
  a valid empty result. See the API contract and localized release notes.

# 1.10.67 — Original battery observation recovery

Opt-in owner status returns the latest valid same-car original positions/charges SOC and paired ranges with original time, bounded to two seconds. Healthy clients/ordinary polls unchanged; no vehicle/database/settings mutation. My T 8.06/828 integration is planned; server publication alone is not client availability. Keeps 1.10.66 low-battery guards. See release notes for actual local tests and pending live acceptance.

# 1.10.66 — Battery reading integrity

Reject contradictory SOC / malformed stream gear before low-battery transitions, reminders and queued delivery. Preserve genuine zero/low thresholds and per-car episode isolation. Regression tests include the observed 0/63 mismatch, malformed gear, recovery and delayed delivery.

# Changelog

## 1.10.69 — Independent multi-phone notification settings

- Treat old replacement enrollment as a safe join; require an explicit installation for unpairing and preserve every other device at capacity/reload.
- Add authenticated, secret-free device inventory and revision-checked, explicitly confirmed removal of one old device.
- Keep charging/navigation per-car preferences separate; preserve source, queue and session isolation. Report pending deliveries only for the requesting installation.

## 1.10.65

- Add authenticated, bounded footprint parking places/history and opt-in timestamped GPS samples. Preserve unknown time, vehicle/range separation, existing response compatibility and database schema. See localized release notes and ROAD_PARKING_API.md.

## 1.10.62

- Low-battery alert stays correct with TeslaMate 4.4.0 empty topics. An empty
  `battery_level`, `state` or `charging_state` is treated as unknown: the last
  known value and the baseline are kept, so 50% -> empty -> 19% still alerts
  once. An empty first value never creates an alert. Empty `shift_state` is
  unchanged (parked).

## 1.10.61

- Lock-secure notification stays correct with TeslaMate 4.4.0, which now
  publishes an empty `shift_state` once the car switches off. An empty value
  counts as parked only when the last reported gear was `P`; after `D`/`R`/`N`
  or with no gear history it is never treated as parked. The last known gear
  is kept in the lock-secure state file.

## 1.10.60

- Read-only owner road-coverage aggregate
  `GET /api/companion/v1/cars/<id>/road-coverage` (`road_coverage_v1`):
  decimated drive trails (~60 m, max 80,000 points, `truncated` flag), 200 m
  visit cells, optional `from`/`to`; `mode` reserved for future colouring.

## 1.10.59

- Destination-arrival notifications add `trip_energy_kwh` and
  `trip_efficiency_wh_per_km` (bounded, rounded; never coordinates).
- Optional ETA share links (`ETA_SHARE_ENABLED`, default off; install/update
  preserve an explicit value). Random 256-bit tokens stored only as hashes,
  4 h maximum, end with navigation, revocable, rate-limited, memory-only.
  Public page `/share/v1/eta/<token>` shows ETA; approximate position only when
  the owner opts in per share.

## 1.10.58

- Build and validate with Go 1.26.10 so the standard library includes the
  crypto/x509 fix for GO-2026-6809. Go 1.26.9 is affected. Keep the existing
  module dependencies, including golang.org/x/net 0.60.0. The Docker build
  image is golang:1.26.10-alpine.
- No Friend Together, charging-settings, parking, navigation, or notification
  behavior change. This source bump is not tagged and is not a production deploy.

## 1.10.57

- Persist an optional originating owner-device id on Friend Together grant
  creation. Old state rows remain null. List responses expose `owner_device_id`
  on GrantView. GET `/grants?owner_device_id=` filters to that install.
- Empty approve bodies still succeed and copy the invitation owner device when
  present. A mismatched explicit owner-device id is rejected. Null or other
  owner ids are never selected by the filter.

## 1.10.56

- Add one owner-authenticated charging-settings synchronization operation for
  explicit charging-popup/Overview-refresh intent only. Independently require
  an enabled car, current MQTT connection baselines, suspended logging, a
  plugged cable and a future scheduled charge; never resume asleep/offline cars.
- Bound logging resume with per-car single-flight, five-minute cooldown and a
  six-second timeout. Accept only TeslaMate's exact 204 acknowledgement from a
  fixed server-configured path; reject redirects and arbitrary commands/URLs.
  Do not enable the broad TeslaMateAPI command switch or send wake/charge commands.
- An accepted request is not fresh telemetry. Existing status reads must obtain
  new settings before clients update estimates. Full reads can delay sleep.
  Passive polls do not invoke this operation; old clients remain compatible.
- Retain charging/sleep reconciliations and data-preserving installers. Require
  exact56 disposable upgrade/failure/repeat/rollback gates against immutable55.

## 1.10.55

- Reconcile charging Live Activities with bounded, passive, read-only TeslaMate
  charging-process/sample observations. Use exact process/start identity and
  persisted sample timestamps; MQTT replay or repeated reads cannot refresh old
  power/SOC/range or invent a physical stop/sleep time.
- Handle fresh database samples arriving after the MQTT baseline without waiting
  for another MQTT message. Keep existing coherent readiness, fleet eligibility,
  polling intervals and delivery throttles; do not wake vehicles.
- Bind live remaining-time receipts to the already-known charging process and
  reject old ETA reuse across a new process or a same-process stop/resume.
- Revalidate nonterminal charging events immediately before delivery and durable
  retries. Serialize charging delivery with a bounded cancellable gate so a late
  start cannot resurrect a terminated activity. Distinguish actual acceptance,
  queued work and ineligible drops; only accepted starts count as delivered.
- Add owner-authenticated optional `charging_observation` diagnostics. Existing
  App foreground charge reads remain separate; this does not add FSD telemetry,
  migrate TeslaMate tables/indexes or upgrade any other stack component.
- Require three real isolated PostgreSQL fixture gates without skips in CI and
  target the disposable lifecycle fixture at exact55 with immutable54 rollback.
  Real APNs, physical charging, production load and untested source schemas
  remain separate acceptance work. Publishing alone does not upgrade servers.

## 1.10.54

- Build and validate with the Go 1.26.9 security patch and update the indirect
  golang.org/x/net dependency to 0.60.0; keep the existing Go major version.
- Refresh the enabled TeslaMate source fleet dynamically, recover new-car
  retained baselines with bounded subscription retries, and reject stale
  connection callbacks. New cars keep server notification defaults; Friend
  Together sharing still requires explicit per-car authorization.
- Treat retained/unknown parking and software observations as baselines, not
  new actions. Prefer coherent software-update aggregates and preserve unknown
  values; the conservative legacy scalar fallback can omit an unconfirmed alert.
- Recheck current installation, source, car and notification preferences before
  initial delivery and retries. Only exact previously authorized Live Activity
  sessions retain terminal cleanup after ordinary notifications are disabled.
- Keep recovered charging/navigation snapshots and ETA anchors honest, preserve
  pending low-battery snoozes across unknown reconnects, and expose authenticated
  per-field receipt/connection diagnostics without inventing vehicle sample times.
- Share strict MQTT namespaces across monitors and safely preserve namespace/pool
  configuration during installation. Bound UTC read-only SQL pools and feature
  probes; add optional state-history keyset pagination without truncating legacy
  responses or changing TeslaMate tables/indexes.
- Local synthetic regression/race/vet and cross-build checks passed; both opt-in
  PostgreSQL fixtures were skipped locally. Real new-car, broker/ACL reconnect,
  APNs delivery, load and the complete version matrix remain separate acceptance
  work. Publishing this release does not upgrade existing self-hosted services.

## 1.10.51

- Add authenticated, read-only tire-pressure history from existing TeslaMate
  position records, including recorded outside temperature and original record
  timestamps. No new logger, weather lookup, vehicle wake, or schema migration.
- Bound requests to 31 days and 2,000 records per page, with source/car/window
  scoped keyset cursors, explicit units, honest missing values, and no location
  fields. Clients can inspect existing records without waiting for new history.
- Advertise `tire_pressure_history_v1` only when the required source schema is
  available; distinguish unsupported sources and read failures from empty data.
- Include the route in installer-managed Caddy routing and manual Caddy/Nginx
  examples. Existing client routes and notification settings remain unchanged.
- Tire-history UI requires a compatible My T build; the backend release alone
  does not add this screen to older App versions.

## 1.10.50

- Preserve `FRIEND_TOGETHER_ENABLED`, `FRIEND_TOGETHER_GUEST_ORIGIN`, and
  `FRIEND_TOGETHER_STATE_PATH` when `install.sh` rewrites `.env` during an
  upgrade, so Friend Together stays on after `update.sh` (HostBox no longer
  needs a manual re-enable after every Companion bump).

## 1.10.49

- Mid-drive destination changes mark the new leg as `leg_kind=reroute` with
  `omit_start`, so trip banners never reattach the original origin.
- Enrichment no longer invents a `start_name` for reroute legs.
- Near the previous destination (≤0.5 km / ≤3 min) or within 45s of another
  reroute, keep Live Activity updates but suppress the ordinary start banner.

## 1.10.48

- When navigation starts without a resolved `start_name`, send Live Activity first
  and wait briefly for origin enrichment before the trip-start alert.
- Once `start_name` arrives (or after ~8s), send a one-shot alert-only
  `navigation_started` so Cloudflare can render 「从…前往…」 / from–to copy.
- Cancel a pending start alert when the leg ends or redirects.

## 1.10.47

- Use the same PostgreSQL keyword DSN for Friend Together vehicle lookup that
  already works for parking and notifications. The previous `postgres:?host=...`
  URL made `OwnsCar` fail with 503 `source_unavailable` while GET `/status`
  still reported ready, so My T could open the invite form then fail to create.
- Keep Friend Together off by default. No TeslaMate schema change.

## 1.10.46

- Copy `internal/friendtogether` into the VPS Docker build context. 1.10.45
  added `COPY internal ./internal` to the Dockerfile, but the installer only
  copied root `*.go` files, so HostBox/CLI upgrades failed with
  `"/internal": not found` and rolled back to the previous version.
- Keep Friend Together off by default. Parking, navigation, pairing, and
  notifications remain unchanged on a normal upgrade.

## 1.10.45

- Add optional Friend Together sharing between independent TeslaMate owners.
  The feature is **off by default**. Existing parking, navigation, pairing,
  notifications, APNs, and capabilities are unchanged until
  `FRIEND_TOGETHER_ENABLED=true` plus a dedicated HTTPS guest origin are set.
- Owner controls stay on `/api/v1/friend-together/*` behind the existing API
  authentication. Guest `/friend/v1/*` is a separate device-bound DPoP surface
  and must not be placed on the owner site or port 8083.
- Capability `friend_together_v1` is advertised only after the service is
  enabled and ready. Disabled installs keep the previous capability list.
- No TeslaMate schema, pairing, notification-preference, or stored-history
  migration is required. A Companion restart ends active v1 shares by design.

## 1.10.44

- Keep the last confirmed destination authoritative when Tesla briefly
  resurrects an older, far-away destination after arrival without usable route
  distance or time. The stale terminal snapshot is staged and discarded when
  parking or route-clear follows, so it cannot create a false destination leg
  or arrival notification.
- Confirm a genuine nearby next stop only after the same candidate persists
  while the vehicle is still authoritatively driving. Pending observations are
  bounded and cannot be trusted after a restart or long gap.
- Clear every prior route metric before committing a genuine redirect, so a
  partial new observation cannot inherit the old leg's zero distance, zero
  minutes, destination coordinates, or arrival battery.
- No API, database, pairing, notification-preference, or stored-history
  migration is required. Vehicle polling and wake behavior are unchanged.

## 1.10.43

- Keep ordered TeslaMate MQTT transition handling responsive by moving the
  parking-event JSON snapshot write out of the message callback. A single
  coalescing worker persists the complete store and flushes it during graceful
  shutdown.
- Skip redundant disk writes for unchanged ordinary battery/range and state
  observations while retaining every named-door receipt used for diagnostics.
- Preserve rapid four-door open/close transitions in arrival order. The same
  nonblocking persistence path covers windows, lock, plug, charging, climate,
  preconditioning, battery heating and charge-port actions.
- No API, database, pairing or stored-data migration is required. Events that
  TeslaMate never emits are still not inferred or added to history.

## 1.10.42

- Preserve the exact pre-install source/configuration on installation failure,
  including removing newly introduced Go files from the restored build context.
  This works even when upgrading with the older installed updater. Failed files
  are retained for recovery; durable notification/parking volumes are untouched.
- Add failure, successful reinstall and interruption regression coverage. Includes
  the navigation lifecycle, truthful delivery, charging classification and bounded
  door receipt diagnostics from 1.10.41. No fabricated historical door events.

## 1.10.41

Version 1.10.40 was not published: its release gate stopped for missing release
notes. This release includes the same reviewed repairs, complete three-language
notes, and an earlier archive-stage check for missing release documentation.

- Preserve each navigation leg while staging incomplete next-stop observations;
  use destination coordinates and fresh parking evidence to distinguish a new
  stop, an address alias, rerouting, and a confirmed arrival.
- Keep queued, awaiting-token, and APNs-accepted delivery outcomes distinct;
  reconcile durable retries without letting stale updates overwrite ended legs.
- Emit charging-stop observations only after actual charging, preserving plug,
  waiting, restart, completion, and unplug transitions without false stops.
- Add bounded per-door MQTT receipt and persistence diagnostics to investigate
  missing driver-front observations without inventing historical events or
  increasing Tesla vehicle polling. Existing pairings and per-car preferences
  are preserved. Physical phone and deliberate door-cycle acceptance remain
  necessary; passing automated tests is not proof of device delivery.

## 1.10.39

- Carry the paired My T saved-source identifier on charging, navigation, and
  Lock Secure deliveries, matching the existing software-update and low-battery
  event contract.
- Scope remote charging/navigation session IDs and per-phone relay event IDs by
  saved source so one iPhone can safely pair two TeslaMate servers that expose
  the same local car ID.
- Preserve legacy pairings without `source_id` until the App refreshes their
  registration; no TeslaMate migration, token change, or vehicle wake is needed.

## 1.10.38

- Capture future open/close transitions for all four named doors while keeping
  the aggregate door topic as a backward-compatible fallback.
- Return the last observed vehicle lock, aggregate door, and four named-door
  values from `companion-status`, alongside the existing individual windows.
- Repair `companion-status` routing during upgrades across system Caddy,
  Docker Caddy, the loopback API edge, and the unified LAN example.
- Return the latest bounded battery/rated-range observation for an active
  online parking interval instead of waiting for the state to end.
- Scope software-update events and delivery identities to the paired saved
  source so equal TeslaMate-local car IDs on different servers cannot collide.

## 1.10.37

- Add category-specific per-vehicle notification preferences while preserving
  the existing per-iPhone, per-server switches as defaults for every vehicle.
- Keep new vehicles on the server defaults automatically, identify overrides
  by stable TeslaMate car ID, and leave the vehicle selected in My T completely
  independent from notification delivery scope.
- Preserve old App behavior on existing installations and do not let an older
  App silently erase overrides it cannot display. A compatible App can send an
  explicit empty override list to restore inheritance for every vehicle.
- Replay an already active charging or navigation card only for the vehicle
  whose Lock Screen preference has just changed from off to on.
- At the eight-phone registry limit, preserve every active phone and evict only
  the oldest paused installation. Known paused phones resume in place, paused
  rows expire after 365 days, and their queued deliveries are removed.

## 1.10.36

- Make every enabled phone subscription cover all vehicles on its TeslaMate
  server, independently of the vehicle currently selected in My T.
- Ignore obsolete incoming `car_ids` filters and migrate stored legacy filters
  to the all-cars rule during Companion startup.
- Return an empty `car_ids` confirmation so old and new Apps converge on the
  same server-scoped delivery behavior without re-pairing.

## 1.10.35

- Add an opt-in, per-iPhone low-battery notification for a selected TeslaMate
  vehicle that is parked, not charging, and strictly below 20 percent.
- Treat the first complete retained MQTT snapshot as baseline-only, settle
  transitions for five seconds, rearm only at 25 percent, and send one stronger
  escalation when a latched episode later falls strictly below 10 percent.
- Keep acknowledge and four-hour snooze state per installation on the user's
  Companion. Charging cancels a pending snooze, and reminders remain one-shot.
- Persist only the minimum episode/action state on the VPS and continue to use
  TeslaMate-reported MQTT data without polling Tesla or waking the vehicle.

## 1.10.34

- Derive charging and navigation delivery IDs separately for every target
  installation while keeping retries for that installation deterministic.
- Prevent two paired iPhones from sharing one relay event identity, including
  separate destination-trip banner deliveries.
- Honor the relay's bounded `Retry-After` lease hint in the durable outbox so
  an in-flight event is not polled repeatedly before it can be reserved again.

## 1.10.33

- Send an immediate navigation update when TeslaMate first resolves the
  authoritative trip origin after the initial Live Activity has already been
  delivered, instead of leaving the corrected origin behind the normal
  throttle timer.
- Keep the existing immediate first verified-distance update and subsequent
  ten-second navigation update throttle unchanged.

## 1.10.32

- Keep refreshing verified driven distance throughout an active destination
  navigation session and immediately deliver its first meaningful value.
- Ignore incomplete or stationary distance samples at or below 0.05 km and
  stop repeating origin database lookups after the authoritative name resolves.

## 1.10.31

- Report a privacy-minimal anonymous vehicle inventory to the official relay
  after push pairing, shortly after startup, and once daily.
- Derive one stable alias per selected TeslaMate car with HMAC-SHA-256 using a
  random Companion-local namespace. The namespace, raw car ID, vehicle name,
  VIN, server address, installation relationship, location, route, telemetry,
  software version, and notification content never enter this statistic.
- Count the same TeslaMate car once across multiple paired iPhones while keeping
  identical local car IDs on different Companion installations distinct.

## 1.10.30

- Treat the nearest TeslaMate drive start address as authoritative for
  destination-trip notifications, preventing an older home geofence from
  becoming the origin of every trip.
- Replay an already active charging or destination Live Activity to the one
  iPhone that has just enabled the feature, without duplicating ordinary trip
  alerts for other subscribers.
- Keep replay delivery installation-specific and add regression coverage for
  preference transitions, charging replay, navigation replay, and stale
  geofence handling.

## 1.10.29

- Report the live TeslaMate version from its internal settings page instead of
  trusting installation-time metadata that can become stale after an upgrade.
- Expose the version source and observation time so My T can distinguish a
  current probe from a fallback value.
- Make installation and updates derive `TESLAMATE_VERSION` from the running
  TeslaMate container before consulting an older saved value.
- Include the live-version probe in release completeness and container build
  checks, with regression tests for live and fallback paths.
- Let trusted deployment tools provide `MY_T_EXPECTED_SHA256`, so a release
  archive can be checked against a separately signed catalog digest in addition
  to its publisher checksum.
- End active navigation state older than 12 hours through the normal terminal
  event path, matching the documented lifecycle and dismissing orphaned Live
  Activities.
- Add tag-release tests, vulnerability scanning, reproducible source archives,
  checksums, and GitHub artifact provenance.

## 1.10.28

- Pin every software, charging, navigation, and lock-secure delivery to the
  official My T relay endpoint instead of trusting a persisted URL.
- Refuse HTTP redirects in relay clients so authorization material cannot be
  forwarded to a different origin.
- Keep navigation notification history allocation statically bounded, matching
  the existing runtime limit.
- Refresh the English, Simplified Chinese, and Traditional Chinese
  compatibility documentation without hard-coding the current My T App Store
  version.

## 1.10.27

- Add a bounded, permissioned, durable per-iPhone push outbox. A transient
  network/relay failure or pending ActivityKit token is retried without one
  successful subscriber hiding another subscriber's failure.
- Pause only the invalid installation on relay/APNs 404/410 and remove its
  queued events. Pausing or unpairing also removes that phone's retry rows.
- Make lock-secure preferences and status installation-specific; an unknown
  phone now receives `not_paired` instead of silently changing global state.
- Stop all push monitors when every subscriber is paused, not only when the
  subscriber table is empty.
- Correct PostgreSQL `connect_timeout` from 60,000 seconds to 10 seconds, add
  read-only/statement timeouts and request contexts, and move navigation
  enrichment queries outside the MQTT state mutex.
- Validate persisted relay URL/installation/secret values again at startup.
- Installer reliability fixes made after 1.10.26 are included in this release.

## 1.10.26

- Lock-screen Live Activities (charging + destination trip) are one subscriber
  flag pair. Destination start/arrival banners use a new `navigation_trip_alerts`
  flag and are not the lock-screen card.
- Capability: `navigation_trip_alerts`. Older My T builds ignore it.

## 1.10.25

- Docker image copies every `*.go` file so a new source (1.10.24
  `push_subscribers.go`) cannot be omitted from `go build`.
- Installer refuses to start the image build if the Dockerfile would drop a
  production `.go` file. CI and `build-release.sh` run the same check.
- Same features as 1.10.24 (per-iPhone push subscribers). 1.10.24 itself
  cannot be installed on a VPS.

## 1.10.24

- Push subscribers: one iPhone is one `installation_id`. Switching TeslaMate
  servers pauses this phone on the previous VPS instead of wiping everyone.
- Coming back to a server resumes the same row (not a new device).
- Each phone can choose software-update, lock-secure, charging lock-screen,
  and destination-trip Live Activity independently, plus which cars.
- Legacy `POST /pair` still upserts. `DELETE /pair` without an installation
  header is rejected when more than one phone is registered.

## 1.10.23

- MQTT discovery treats a Restarting / Exited Docker Mosquitto as missing.
- If HostBox left `MQTT_BROKER_URL=tcp://mosquitto:1883` but that container
  cannot start (config EACCES) and host `:1883` is listening, install uses
  `host.docker.internal` instead of killing TeslaMateAPI.
- TeslaMate charges and trips still work if Companion is off.

## 1.10.22

- TeslaMate 4.1: live companion-status overlay for per-window, sunroof, service mode, and software download/install percent.

## 1.10.21

- Keeps one navigation Live Activity when Tesla only renames the destination
  (`住家` ↔ street address) or has not published remaining distance yet.
- Collapses extra spaces in vehicle display names so lock-screen cards match
  the App (`Lily's  Car` → `Lily's Car`).
- Backward compatible with previous My T versions; no API or stored-data
  migration.

## 1.10.20

- Stops treating leftover TeslaMateAPI `:18081` as the public My T port during
  install or update (that made the edge and API share one port and 404 on
  `/api/v1/capabilities`).
- If the public-edge capabilities check fails, restores the compose backup and
  continues instead of aborting the whole upgrade.
- Tunnel / HostBox sidecar installs skip the public 8081 edge when loopback
  `:8083` already serves Companion capabilities.
- Backward compatible with previous My T versions; no API or stored-data
  migration.

## 1.10.19

- Ignores a stale `host.docker.internal` MQTT address during install or update
  when Mosquitto is actually a Docker Compose service and no broker listens on
  the host's port 1883.
- Prefers the live Docker Mosquitto service and shared TeslaMate network over
  saved HostBox or prior-install host-MQTT values, while preserving explicit
  external MQTT hosts and genuine host-based brokers.
- Keeps the verified release archive, checksum, backup, rollback, and complete
  readiness checks used by previous 1.10 releases.
- Backward compatible with previous My T versions; no API or stored-data
  migration.

## 1.10.18

- Keeps one navigation session when Tesla changes only the destination label
  (for example, a street address becomes `Home`) while the remaining route is
  effectively unchanged.
- Navigation end events now include an explicit `end_reason`, allowing the push
  relay to distinguish genuine arrival from redirects and cancellations.
- Prevents label-only route updates from generating redundant end/start push
  pairs while preserving genuine mid-drive destination changes.
- Builds with Go 1.26.6 so the released binary includes the current standard
  library security fixes required by the vulnerability gate.
- Backward compatible with previous My T versions; no stored-data migration.

## 1.10.17

- Repackages the audited current `main` line so the public release includes the
  updater's transient-download retries and the patched Go dependencies already
  verified by CI.
- Updates the build image to Go 1.26.5 / Alpine 3.24 and includes `lib/pq`
  1.12.3 plus `x/net` 0.56.0.
- Release publishing now selects only the exact current-version archive and
  checksum, verifies the local checksum, and fails closed if an immutable
  same-named remote asset has a different digest.
- No API or stored-data migration; backward compatible with previous My T
  versions.

## 1.10.16

- Lock-secure monitoring now establishes a retained-MQTT baseline before
  sending alerts, preventing a stale already-locked snapshot from looking like
  a new lock transition after install or restart.
- Status now distinguishes saved configuration from active MQTT readiness and
  advertises the complete App-bundled sound set.
- Lock-secure relay events no longer contain a sound preference. My T 4.13 and
  later apply each iPhone's private, device-local sound after delivery.
- Backward compatible with previous My T versions.

## 1.10.15

- **HostBox build reliability:** Dockerfile lists production Go sources explicitly;
  installer verifies files before build; `docker compose build --progress=plain`.
- Runtime `mem_limit` 256m → **512m**.
- Still backward compatible with previous My T versions.

## 1.10.14

- **Fix HostBox / install image build:** `install.sh` now copies **all** `*.go`
  sources into `/opt/my-t-companion` (was a fixed list). 1.10.13 omitted
  `lock_secure_notification.go`, so `docker build` failed with
  `undefined: lockSecureNotificationMonitor`.
- Still fully backward compatible with previous My T versions (same as 1.10.13).

## 1.10.13

- **Optional lock-secure push** (`vehicle_lock_secure`): when locked and no user
  present, can notify via the existing APNs relay. Off by default; requires push
  pairing and server-confirmed prefs.
- `GET/PUT /api/v1/notifications/lock-secure`; capability `lock_secure_push`.
- **Backward compatible:** no change to existing APIs; `app_compatibility`
  minimum **3.10** / recommended **3.30** unchanged. Older My T ignores the new
  capability and keeps working on the same base URL.

## 1.10.12

- **Fix install crash:** `docker-compose.yml` generation with `extra_hosts` no longer
  glues the next key onto the same line (`go-yaml did not find expected key` at L18).
  HostBox「安装增强」and `install.sh` failed on system-MQTT hosts (1.10.11 regression).

## 1.10.11

- **MQTT discovery (P1):** detect docker mosquitto service **or** host `:1883`
  (HostBox system broker) and set `host.docker.internal` + `extra_hosts` automatically.
- Shared Docker network selection also considers MQTT container when present.
- **`myt-doctor.sh`:** read-only diagnostics (healthz, capabilities, MQTT hosts, edge,
  unified entry). Installed as `/opt/my-t-companion/myt-doctor.sh`.

## 1.10.10

- **Fix reported Companion version:** binary no longer hardcodes `1.10.8`. Version is
  `//go:embed` from the `VERSION` file (Dockerfile copies `VERSION` into the build).
  1.10.9 packages incorrectly still answered `capabilities.version=1.10.8`.
- Capabilities may include `teslamate_version` from env `TESLAMATE_VERSION` (installer
  fills this from the running TeslaMate container image tag) so My T can show TeslaMate
  version without scraping LiveView HTML on HostBox IP/Tunnel/Access setups.

## 1.10.9

- **Installer (P0):** no longer requires TeslaMate `.env`. Secrets are resolved from
  shell env → `docker compose config` → running containers → optional `.env` → prior
  companion install. Clear error if `DATABASE_PASS` is still missing.
- Discover `DATABASE_USER` / `DATABASE_NAME` / `DATABASE_HOST` and `MQTT_BROKER_URL`
  (or `MQTT_HOST`+`MQTT_PORT`) when present; write them into companion compose.
- Prefer a Docker network shared with TeslaMate/API when choosing `TESLAMATE_NETWORK`.
- **Gateway (P0):** `Caddyfile.snippet` / `nginx.snippet.conf` / system-Caddy install
  route all `/api/v1/notifications/*` (software-update **and** charging/navigation
  Live Activity status). LAN example routes aligned.

## 1.10.8

- Harden navigation `start_name` so destination-trip history reliably shows **from → to**:
  sticky last geofence after leaving a fence, open-drive start address, first
  reverse-geocoded position on the open drive, previous completed-drive end place,
  and mid-session backfill when TeslaMate addresses land late.
- Push payload and history continue to carry `start_name` on every navigation event.

## 1.10.7

- Record `start_name` on navigation push history (live geofence or open-drive start label) for App start → destination trip titles.
- Align English, Simplified Chinese, and Traditional Chinese documentation with
  My T 3.32 and the public My-T-App availability/setup repository.
- Correct current install/update examples, security support version, manual
  Compose image tag, and CI image naming to Companion 1.10.7.

## 1.10.6

- Mid-drive destination change ends the previous navigation session as `redirected` and starts a new session for the new destination (closed loops for destination-trip UI).

## 1.10.4

- Persist navigation push sessions and expose `GET /api/v1/cars/{id}/navigation/push-history` (`navigation_push_history`).
- Attach real trip timing on navigation end events (`trip_started_at`, `trip_ended_at`, `duration_minutes`) for authentic Live Activity end frames.
- Includes 1.10.3 history API work and 1.10.2 domain/unpair hardening.

## 1.10.2

- Added localized App compatibility metadata to `/api/v1/capabilities` so My T can safely recommend or require an App update only when the corresponding App Store version is available.
- Made `https://push.my-tesla.app/v1/events` the only trusted push relay endpoint and removed both former relay addresses from the allowlist.

## 1.10.1

- Start destination-navigation Live Activities as soon as a genuine driving
  state and destination are present; distance and ETA may arrive afterward.
- Preserve active navigation sessions across service restarts and end orphaned
  Lock Screen activities when fresh TeslaMate state does not confirm them.
- Deliver navigation end events on an independent worker so ordinary update
  retries cannot delay trip closure.

## 1.10.0

- Keep genuine parking observations long-term by default, bounded to the newest
  50,000 events instead of deleting them after 365 days.
- Bound temporary navigation, charging, and notification delivery state by age
  and entry count.
- Add durable-state backup, verified restore, and storage-status commands for
  clean VPS migration without changing TeslaMate PostgreSQL.

## 1.9.3

- Make repeated App pairing idempotent so existing software, charging, and
  navigation MQTT clients are not recreated with duplicate client IDs.
- Disconnect an existing MQTT client before applying genuinely changed pairing
  credentials, and keep a single charging/navigation delivery worker.
- Add a repeated-pairing regression test covering all three push monitors.
- Bound the Companion container to 1 CPU, 256 MB memory, and 128 processes.
- Rotate Docker JSON logs at 10 MB with three retained files.

## 1.9.2

- Fix the Caddy upgrade path so the new parking-event route is written only
  after the temporary route file has been created.
- Add a regression test for route-file initialization order.

## 1.9.1

- Fix the one-command installer so it copies the new parking-event monitor
  source into the installation directory before building the container.
- Keep 1.9.0 data/API behavior unchanged.

## 1.9.0

- Persist future-only genuine TeslaMate MQTT parking transitions for plug and
  charging, lock/Sentry/openings, climate, preconditioning, battery heating,
  and charge-port state.
- Treat each first retained MQTT value as a baseline so install and restart do
  not fabricate history.
- Add an authenticated date-range parking-event endpoint with 365-day default
  retention and first-observed timestamp semantics.
- Advertise feature-level charging, security, and climate event capabilities
  so older and non-Companion My T installations remain unaffected.

## 1.8.0

- Renamed the product and all pre-release technical identifiers to My T
  Companion.
- Moved the canonical repository and release download paths to
  `MatchHar/My-T-Companion`.
- Added complete trilingual descriptions of parking, navigation, Live Activity,
  and software-notification capabilities.
- Kept TeslaMate PostgreSQL access read-only and preserved all security
  controls from 1.7.1.

## 1.7.1 — 2026-07-28

- Retry push-to-start with the newest complete snapshot after a Live Activity
  token becomes available instead of leaving an active session permanently
  undelivered.
- Require both current battery percentage and current rated range before
  starting a charging Live Activity.
- Immediately catch up with the latest complete charging/navigation snapshot
  after push-to-start succeeds.
- Add trailing coalesced navigation updates so the final change inside the
  15-second window is not lost.
- Shorten blocking start retries so later genuine MQTT readings can recover a
  session after token registration.

## 1.7.0 — 2026-07-28

- Added privacy-minimal TeslaMate MQTT monitoring for genuine active
  destination navigation.
- Added remote navigation Live Activity push-to-start, update, and end events
  for compatible My T builds.
- Added remaining distance/time, arrival battery, and verified current-drive
  progress without transmitting coordinates or trajectory through the relay.
- Preserved the last valid destination while ending an activity and supported
  destination changes during an active drive.
- Added authenticated navigation delivery status while keeping navigation
  optional and preserving the ordinary in-App destination card without VPS.

## 1.6.1 — 2026-07-28

- Added privacy-minimal TeslaMate MQTT monitoring for genuine charging start,
  update, and end events.
- Added ActivityKit push-to-start support so My T can present a charging Live
  Activity while the App is not open.
- Added true battery percentage, rated-range gain, charging power, remaining
  time, and completion-time updates at 45 seconds normally and 15 seconds at
  50 kW or above.
- Added an authenticated charging Live Activity delivery-status endpoint.
- Continued to exclude VIN, location, routes, TeslaMate credentials, and kWh
  from the charging push payload.

## 1.5.1

- Upgrade Eclipse Paho MQTT to 1.5.1.
- Upgrade `golang.org/x/net` to 0.55.0 to address published networking,
  parser, and proxy security advisories.
- Build with Go 1.25. No API, pairing, database, or deployment behavior
  changes.

## 1.5.0

- Subscribe to TeslaMate's genuine MQTT software-update fields.
- Persist per-car state and delivered event IDs across container restarts.
- Send privacy-minimal, HMAC-SHA256 signed events to a configured HTTPS My T
  APNs relay with bounded retry.
- Add authenticated notification status at
  `/api/v1/notifications/software-update/status`.
- Keep push disabled unless installation ID, relay URL, and relay secret are
  configured together. Payloads exclude VIN, location, TeslaMate credentials,
  battery, route, and driving history.

## 1.4.1

### Added

- Immutable, checksummed GitHub Release installation and update flow.
- Installed updater that can select a version and back up the current
  installation before applying it.
- Unified-route verification for the capabilities, parking-state, and
  current-drive endpoints.
- LAN Caddy and host Nginx examples, plus explicit guidance for Traefik,
  containerized Caddy, VPN, and direct-LAN installations.
- CI, deterministic release-archive generation, contribution guidance, safe
  issue templates, and a public-release checklist.

### Changed

- Full install success is reported only when both the loopback service and the
  authenticated My T base URL work.
- Documentation now distinguishes files/routes created by the installer from
  TeslaMate data, which is never copied or modified.

### Security

- Release archives must be verified against their published SHA-256 manifests.
- Update failures retain recovery backups and do not silently replace the
  working installation.

### Compatibility and known limits

- Works with VPS and private-LAN TeslaMate deployments when TeslaMateAPI and
  the companion share one protected reverse-proxy address.
- Nginx, Traefik, containerized Caddy, and custom proxies may require manual
  route configuration.
- The companion cannot recover samples TeslaMate never stored, and it does not
  add Parking Monitor screens to My T versions that do not support them.

## 1.4.0

- Install all three reverse-proxy routes on a clean Caddy deployment.
- Enforce PostgreSQL read-only transactions.
- Run the container as a non-root user with a read-only filesystem, no Linux
  capabilities, and `no-new-privileges`.
- Add database-aware container health checking and HTTP server timeouts.
- Compare direct API tokens in constant time.
- Refuse authentication reuse when the existing `/api/ping` probe is publicly
  accessible.
- Add repeatable uninstall support, baseline unit tests, compatibility matrix,
  and security guidance.
- Unify service, image, Compose, and API release-candidate version metadata.
- Allow `update.sh` to run safely from the installed directory without trying
  to copy source files onto themselves.

## 1.3.0

- Add reliable current-drive trajectory and incremental point paging.
- Preserve immutable first-point semantics for live navigation.

## 1.2.0

- Reject stale parking boundary telemetry and expose observation timestamps.

## 1.1.0

- Reuse the existing TeslaMate API authentication boundary.

## 1.0.0

- Initial private parking state-history implementation.

## 1.10.9
- install.sh: after process start, auto-wire Companion onto the same My T API URL (system Caddy, docker Caddyfile, or host edge on the API port). Verifies /api/v1/capabilities on that URL. Does not modify TeslaMateAPI.
