#!/usr/bin/env bash
set -euo pipefail

TESLAMATE_DIR="${TESLAMATE_DIR:-/opt/teslamate}"
INSTALL_DIR="${INSTALL_DIR:-/opt/my-t-companion}"
COMPOSE_PROJECT="${COMPOSE_PROJECT:-my-t-companion}"
SOURCE_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
VERSION_FILE="$SOURCE_DIR/VERSION"
[[ -f "$VERSION_FILE" ]] || {
  printf '[My T Companion] ERROR: VERSION file is missing.\n' >&2
  exit 1
}
VERSION="$(tr -d '[:space:]' < "$VERSION_FILE")"
ENV_FILE="$INSTALL_DIR/.env"
COMPOSE_FILE="$INSTALL_DIR/docker-compose.yml"
CADDY_FILE="${CADDY_FILE:-/etc/caddy/Caddyfile}"
MY_T_BASE_URL="${MY_T_BASE_URL:-}"
MY_T_AUTH_HEADER="${MY_T_AUTH_HEADER:-}"
MY_T_AUTH_PROBE_URL="${MY_T_AUTH_PROBE_URL:-}"
PUSH_INSTALLATION_ID="${PUSH_INSTALLATION_ID:-}"
PUSH_RELAY_URL="${PUSH_RELAY_URL:-}"
PUSH_RELAY_SECRET="${PUSH_RELAY_SECRET:-}"

log() {
  printf '[My T Companion] %s\n' "$*"
}

fail() {
  printf '[My T Companion] ERROR: %s\n' "$*" >&2
  exit 1
}

require_command() {
  command -v "$1" >/dev/null 2>&1 || fail "Missing required command: $1"
}

[[ -f "$SOURCE_DIR/upgrade-policy.sh" ]] || fail "Release missing upgrade policy."
source "$SOURCE_DIR/upgrade-policy.sh"
myt_acquire_operation_lock
myt_guard_version "$VERSION"

read_env_value() {
  local key="$1"
  local file="$2"
  local line
  [[ -f "$file" ]] || return 1
  line="$(grep -E "^${key}=" "$file" 2>/dev/null | tail -n 1 || true)"
  [[ -n "$line" ]] || return 1
  printf '%s' "${line#*=}" | sed -e 's/^"//' -e 's/"$//' -e "s/^'//" -e "s/'$//"
}

# Strip quotes from a KEY=value line value.
strip_env_val() {
  printf '%s' "$1" | sed -e 's/^"//' -e 's/"$//' -e "s/^'//" -e "s/'$//"
}

# Read KEY from a running container's Config.Env.
container_env() {
  local container="$1"
  local key="$2"
  local line
  [[ -n "$container" ]] || return 1
  line="$(
    docker inspect "$container" \
      --format '{{range .Config.Env}}{{println .}}{{end}}' 2>/dev/null \
      | grep -E "^${key}=" | tail -n 1 || true
  )"
  [[ -n "$line" ]] || return 1
  strip_env_val "${line#*=}"
}

# Parse KEY from `docker compose config` YAML-ish environment blocks (best-effort).
compose_config_env() {
  local key="$1"
  local cfg="$2"
  local line
  line="$(
    printf '%s\n' "$cfg" \
      | grep -E "^[[:space:]]+${key}:[[:space:]]" \
      | head -n 1 \
      | sed -E "s/^[[:space:]]+${key}:[[:space:]]*//" \
      || true
  )"
  [[ -n "$line" ]] || return 1
  strip_env_val "$line"
}

# Resolve config in order: existing shell env → compose config → container → .env → companion .env.
resolve_secret() {
  local key="$1"
  local alt_keys="${2:-}"
  local val=""
  local k
  local container

  # 1) Already exported (HostBox / operator overrides)
  for k in $key $alt_keys; do
    val="$(eval "printf '%s' \"\${$k-}\"")"
    if [[ -n "$val" ]]; then
      printf '%s' "$val"
      return 0
    fi
  done

  # 2) docker compose config (interpolated compose + env_file)
  if [[ -n "${COMPOSE_CONFIG_CACHE:-}" ]]; then
    for k in $key $alt_keys; do
      val="$(compose_config_env "$k" "$COMPOSE_CONFIG_CACHE" || true)"
      if [[ -n "$val" && "$val" != "null" ]]; then
        printf '%s' "$val"
        return 0
      fi
    done
  fi

  # 3) Running containers (database / teslamateapi / teslamate)
  for container in \
    "${DATABASE_CONTAINER:-}" \
    "${API_CONTAINER:-}" \
    "${TESLAMATE_CONTAINER:-}"; do
    [[ -n "$container" ]] || continue
    for k in $key $alt_keys; do
      val="$(container_env "$container" "$k" || true)"
      if [[ -n "$val" ]]; then
        printf '%s' "$val"
        return 0
      fi
    done
  done

  # 4) TeslaMate .env (optional — many installs only use compose environment:)
  if [[ -f "$TESLAMATE_DIR/.env" ]]; then
    for k in $key $alt_keys; do
      val="$(read_env_value "$k" "$TESLAMATE_DIR/.env" || true)"
      if [[ -n "$val" ]]; then
        printf '%s' "$val"
        return 0
      fi
    done
  fi

  # 5) Prior companion install
  if [[ -f "$ENV_FILE" ]]; then
    for k in $key $alt_keys; do
      val="$(read_env_value "$k" "$ENV_FILE" || true)"
      if [[ -n "$val" ]]; then
        printf '%s' "$val"
        return 0
      fi
    done
  fi

  return 1
}

find_compose_service_id() {
  local svc
  (
    cd "$TESLAMATE_DIR"
    for svc in "$@"; do
      id="$(docker compose ps -q "$svc" 2>/dev/null || true)"
      if [[ -n "$id" ]]; then
        printf '%s' "$id"
        return 0
      fi
    done
    return 1
  )
}

# Prefer a Docker network shared with TeslaMate / API, not an unrelated side network.
pick_shared_network() {
  local db_id="$1"
  local other_ids="$2"
  local nets
  local n
  local oid
  nets="$(
    docker inspect "$db_id" \
      --format '{{range $name, $_ := .NetworkSettings.Networks}}{{$name}}{{"\n"}}{{end}}' 2>/dev/null \
      || true
  )"
  [[ -n "$nets" ]] || return 1
  while IFS= read -r n; do
    [[ -n "$n" ]] || continue
    for oid in $other_ids; do
      [[ -n "$oid" ]] || continue
      if docker inspect "$oid" \
        --format '{{range $name, $_ := .NetworkSettings.Networks}}{{$name}}{{"\n"}}{{end}}' 2>/dev/null \
        | grep -qx "$n"; then
        printf '%s' "$n"
        return 0
      fi
    done
  done <<< "$nets"
  # Fallback: first network on the database container
  printf '%s' "$(printf '%s\n' "$nets" | head -n 1)"
}

if [[ "${EUID:-$(id -u)}" -ne 0 ]]; then
  fail "Run with sudo or as root."
fi

require_command docker
require_command openssl
require_command sed
require_command awk
require_command curl

[[ -d "$TESLAMATE_DIR" ]] || fail "TeslaMate directory not found: $TESLAMATE_DIR"
[[ -f "$TESLAMATE_DIR/docker-compose.yml" || -f "$TESLAMATE_DIR/compose.yml" || -f "$TESLAMATE_DIR/compose.yaml" ]] \
  || fail "TeslaMate docker-compose.yml (or compose.yml) not found in $TESLAMATE_DIR."
# .env is optional: many deployments put secrets only in compose environment: blocks.
[[ "$VERSION" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] \
  || fail "Invalid or missing VERSION file."
[[ -f "$SOURCE_DIR/Dockerfile" && -f "$SOURCE_DIR/main.go" &&
   -f "$SOURCE_DIR/teslamate_version.go" &&
   -f "$SOURCE_DIR/notification.go" && -f "$SOURCE_DIR/charging_notification.go" &&
   -f "$SOURCE_DIR/navigation_notification.go" && -f "$SOURCE_DIR/parking_event_monitor.go" &&
   -f "$SOURCE_DIR/storage_policy.go" && -f "$SOURCE_DIR/lock_secure_notification.go" &&
   -f "$SOURCE_DIR/push_subscribers.go" ]] \
  || fail "Run install.sh from a complete My-T-Companion checkout."

log "Checking the existing TeslaMate deployment"
DATABASE_CONTAINER="$(
  find_compose_service_id database db postgres teslamate-db teslamate_db || true
)"
if [[ -z "$DATABASE_CONTAINER" ]]; then
  # Last resort: running postgres-like container
  DATABASE_CONTAINER="$(
    docker ps --format '{{.ID}} {{.Names}} {{.Image}}' 2>/dev/null \
      | awk 'tolower($0) ~ /postgres|teslamate.*db|\/db$/ { print $1; exit }' || true
  )"
fi
[[ -n "$DATABASE_CONTAINER" ]] || fail "TeslaMate database container is not running (tried service names: database, db, postgres, …)."

API_CONTAINER="$(
  find_compose_service_id teslamateapi api teslamate-api || true
)"
TESLAMATE_CONTAINER="$(
  find_compose_service_id teslamate || true
)"
mqtt_container_healthy() {
  local id="${1:-}"
  local running restarting status
  [[ -n "$id" ]] || return 1
  running="$(docker inspect "$id" --format '{{.State.Running}}' 2>/dev/null || echo false)"
  restarting="$(docker inspect "$id" --format '{{.State.Restarting}}' 2>/dev/null || echo true)"
  status="$(docker inspect "$id" --format '{{.State.Status}}' 2>/dev/null || echo '')"
  [[ "$running" == "true" && "$restarting" == "false" && "$status" == "running" ]]
}

MQTT_CONTAINER="$(
  find_compose_service_id mosquitto mqtt eclipse-mosquitto broker || true
)"
# docker compose ps -q returns Exited / Restarting containers too. A dead
# eclipse-mosquitto (config EACCES on some HostBox-native VPS) must not win
# over a working host broker on :1883.
if [[ -n "$MQTT_CONTAINER" ]] && ! mqtt_container_healthy "$MQTT_CONTAINER"; then
  log "MQTT: docker mosquitto present but not healthy (running=$(docker inspect "$MQTT_CONTAINER" --format '{{.State.Running}} {{.State.Status}}' 2>/dev/null || echo unknown)) — ignoring"
  MQTT_CONTAINER=""
fi

COMPOSE_CONFIG_CACHE="$(
  cd "$TESLAMATE_DIR"
  docker compose config 2>/dev/null || true
)"

# Prefer a network shared with API / TeslaMate / MQTT when those containers exist.
database_network="$(
  pick_shared_network "$DATABASE_CONTAINER" "${API_CONTAINER:-} ${TESLAMATE_CONTAINER:-} ${MQTT_CONTAINER:-}" || true
)"
[[ -n "$database_network" ]] || fail "Unable to detect the TeslaMate Docker network."
log "Using Docker network: $database_network"

database_pass="$(
  resolve_secret DATABASE_PASS "TM_DB_PASS POSTGRES_PASSWORD POSTGRES_PASS" || true
)"
[[ -n "$database_pass" ]] || fail "DATABASE_PASS not found. Sources tried: shell env, docker compose config, running containers, $TESLAMATE_DIR/.env. Export DATABASE_PASS=… and re-run."

database_user="$(
  resolve_secret DATABASE_USER "POSTGRES_USER TM_DB_USER" || printf 'teslamate'
)"
road_history="${MYT_ROAD_HISTORY-$(read_env_value MYT_ROAD_HISTORY "$ENV_FILE" || printf readonly)}"
[[ "$road_history" == readonly ]] || road_history=off
database_name="$(
  resolve_secret DATABASE_NAME "POSTGRES_DB TM_DB_NAME" || printf 'teslamate'
)"
database_host="$(
  resolve_secret DATABASE_HOST "POSTGRES_HOST" || true
)"
if [[ -z "$database_host" ]]; then
  # Prefer compose service name that answered for the DB container
  database_host="$(
    docker inspect "$DATABASE_CONTAINER" --format '{{index .Config.Labels "com.docker.compose.service"}}' 2>/dev/null || true
  )"
fi
[[ -n "$database_host" ]] || database_host="database"

mqtt_broker_url="$(
  resolve_secret MQTT_BROKER_URL "MQTT_URL" || true
)"
# A namespace belongs to the TeslaMate source, not the first environment block
# of another compose service. An explicitly empty operator override is valid.
read_live_mqtt_namespace() {
  local container="$1" entries line value=""
  # Quote each complete entry before line selection. Literal quotes, backslashes
  # and embedded CR/LF remain escaped bytes and fail namespace validation; unlike
  # the generic credential reader, this must not normalize a different source.
  entries="$(docker inspect "$container" --format '{{range .Config.Env}}{{printf "%q\n" .}}{{end}}' 2>/dev/null)" || return 1
  while IFS= read -r line; do
    if [[ "$line" == '"MQTT_NAMESPACE='*'"' ]]; then
      value="${line#\"MQTT_NAMESPACE=}"
      value="${value%\"}"
    fi
  done <<< "$entries"
  printf '%s' "$value"
}

resolve_mqtt_namespace() {
  if [[ "${MQTT_NAMESPACE+x}" == x ]]; then
    printf '%s' "$MQTT_NAMESPACE"
  elif [[ -n "${TESLAMATE_CONTAINER:-}" ]]; then
    read_live_mqtt_namespace "$TESLAMATE_CONTAINER"
  elif [[ -f "$TESLAMATE_DIR/.env" ]] && read_env_value MQTT_NAMESPACE "$TESLAMATE_DIR/.env"; then
    :
  else
    read_env_value MQTT_NAMESPACE "$ENV_FILE" || true
  fi
}
# A sentinel preserves trailing LF bytes that command substitution otherwise
# strips. Keep the resolver's exit status rather than the sentinel printf's.
mqtt_namespace="$(resolve_mqtt_namespace; namespace_status=$?; printf '.'; exit "$namespace_status")" || fail "Unable to resolve MQTT_NAMESPACE."
mqtt_namespace="${mqtt_namespace%.}"
if [[ ${#mqtt_namespace} -gt 128 || "$mqtt_namespace" == *[!a-zA-Z0-9_.-]* ]]; then
  fail "Invalid MQTT_NAMESPACE: use at most 128 ASCII letters, digits, dots, underscores or hyphens."
fi

# Accept a deliberately canonical, shell/dotenv-safe subset of Go durations:
# decimal components with ns/us/ms/s/m/h units, at most nanosecond precision,
# no signs, leading zeros, whitespace or shell characters. Bound every number
# before arithmetic; the largest permitted total (24h) is exactly representable.
valid_database_pool_duration() {
  local value="$1"
  [[ -n "$value" && ${#value} -le 128 && "$value" != *[!0-9.numsh]* ]] || return 1
  LC_ALL=C awk -v duration="$value" '
    BEGIN {
      maximum = 86400000000000
      factors["ns"] = 1; factors["us"] = 1000; factors["ms"] = 1000000
      factors["s"] = 1000000000; factors["m"] = 60000000000; factors["h"] = 3600000000000
      while (length(duration)) {
        if (!match(duration, /^[0-9]+(\.[0-9]+)?/)) exit 1
        number = substr(duration, 1, RLENGTH)
        duration = substr(duration, RLENGTH + 1)
        if (!match(duration, /^(ns|us|ms|s|m|h)/)) exit 1
        unit = substr(duration, 1, RLENGTH)
        duration = substr(duration, RLENGTH + 1)
        split(number, pieces, ".")
        whole = pieces[1]; fraction = pieces[2]
        if (length(whole) > 14 || (length(whole) > 1 && substr(whole, 1, 1) == "0")) exit 1
        precision = unit == "ns" ? 0 : unit == "us" ? 3 : unit == "ms" ? 6 : 9
        if (length(fraction) > precision || whole + 0 > maximum / factors[unit]) exit 1
        while (length(fraction) < precision) fraction = fraction "0"
        fractional_ns = precision ? (fraction + 0) * (factors[unit] / (10 ^ precision)) : 0
        total += (whole + 0) * factors[unit] + fractional_ns
        if (total > maximum) exit 1
      }
      exit total >= 1000000000 ? 0 : 1
    }
  '
}

validate_database_pool_config() {
  [[ "$database_max_open_conns" =~ ^([1-9]|[1-5][0-9]|6[0-4])$ ]] || return 1
  [[ "$database_max_idle_conns" =~ ^(0|[1-9]|[1-5][0-9]|6[0-4])$ ]] || return 1
  (( 10#$database_max_idle_conns <= 10#$database_max_open_conns )) || return 1
  valid_database_pool_duration "$database_conn_max_idle_time" || return 1
  valid_database_pool_duration "$database_conn_max_lifetime" || return 1
}

database_max_open_conns="${DATABASE_MAX_OPEN_CONNS-$(read_env_value DATABASE_MAX_OPEN_CONNS "$ENV_FILE" || printf 8)}"
database_max_idle_conns="${DATABASE_MAX_IDLE_CONNS-$(read_env_value DATABASE_MAX_IDLE_CONNS "$ENV_FILE" || printf 2)}"
database_conn_max_idle_time="${DATABASE_CONN_MAX_IDLE_TIME-$(read_env_value DATABASE_CONN_MAX_IDLE_TIME "$ENV_FILE" || printf 5m)}"
database_conn_max_lifetime="${DATABASE_CONN_MAX_LIFETIME-$(read_env_value DATABASE_CONN_MAX_LIFETIME "$ENV_FILE" || printf 30m)}"
validate_database_pool_config || fail "Invalid database pool configuration: use max-open 1..64, idle 0..max-open and canonical durations from 1s to 24h (ns/us/ms/s/m/h; no whitespace or shell characters)."
mqtt_needs_host_gateway=false
host_mqtt_listening=false
# Containers use docker0 / host-gateway (172.17.0.1), not 127.0.0.1.
if ss -lntp 2>/dev/null | grep -qE '(0\.0\.0\.0|\*):1883\b' \
  || netstat -lntp 2>/dev/null | grep -qE '0\.0\.0\.0:1883\b'; then
  host_mqtt_listening=true
fi
# Stale HostBox / prior install may leave MQTT_BROKER_URL=host.docker.internal in
# companion .env even when Mosquitto only runs as a Docker service (1883 not on host).
# Prefer live Docker topology over that saved value so upgrades do not re-break MQTT.
if [[ -n "$mqtt_broker_url" && "$mqtt_broker_url" == *host.docker.internal* && -n "$MQTT_CONTAINER" ]]; then
  log "MQTT: ignoring stale host.docker.internal (docker mosquitto present)"
  mqtt_broker_url=""
fi
# Opposite stale value: HostBox 89 exported tcp://mosquitto:1883 even when the
# docker broker was crash-looping and host :1883 was the working broker.
if [[ -n "$mqtt_broker_url" && "$mqtt_broker_url" == *://mosquitto:* && -z "$MQTT_CONTAINER" && "$host_mqtt_listening" == true ]]; then
  log "MQTT: ignoring tcp://mosquitto (docker broker unhealthy, host :1883 listening)"
  mqtt_broker_url=""
fi
if [[ -z "$mqtt_broker_url" ]]; then
  mqtt_host="$(resolve_secret MQTT_HOST "" || true)"
  mqtt_port="$(resolve_secret MQTT_PORT "" || printf '1883')"
  # Prefer Docker mosquitto on the TeslaMate network over a stale MQTT_HOST=host.docker.internal
  if [[ -n "$MQTT_CONTAINER" ]]; then
    mqtt_svc="$(
      docker inspect "$MQTT_CONTAINER" --format '{{index .Config.Labels "com.docker.compose.service"}}' 2>/dev/null || true
    )"
    [[ -n "$mqtt_svc" ]] || mqtt_svc="mosquitto"
    if [[ -n "$mqtt_host" && "$mqtt_host" != "host.docker.internal" && "$mqtt_host" != "localhost" && "$mqtt_host" != "127.0.0.1" ]]; then
      # Explicit non-host MQTT_HOST wins (e.g. mqtt.example.com)
      mqtt_broker_url="tcp://${mqtt_host}:${mqtt_port}"
      log "MQTT: using MQTT_HOST=$mqtt_host"
    else
      mqtt_broker_url="tcp://${mqtt_svc}:1883"
      log "MQTT: docker service '$mqtt_svc' on TeslaMate network"
    fi
  elif [[ -n "$mqtt_host" ]]; then
    mqtt_broker_url="tcp://${mqtt_host}:${mqtt_port}"
    # host-gateway / bare IP / localhost → Docker needs host.docker.internal mapping
    if [[ "$mqtt_host" == "host.docker.internal" || "$mqtt_host" == "localhost" || "$mqtt_host" == "127.0.0.1" ]]; then
      mqtt_needs_host_gateway=true
      mqtt_broker_url="tcp://host.docker.internal:${mqtt_port}"
    fi
  elif [[ "$host_mqtt_listening" == true ]]; then
    # HostBox and many VPS: system mosquitto, not a compose service
    mqtt_broker_url="tcp://host.docker.internal:1883"
    mqtt_needs_host_gateway=true
    log "MQTT: host listener :1883 → host.docker.internal (system broker)"
  else
    mqtt_broker_url="tcp://mosquitto:1883"
    log "MQTT: default tcp://mosquitto:1883 (ensure broker is reachable on the stack network)"
  fi
elif [[ "$mqtt_broker_url" == *host.docker.internal* || "$mqtt_broker_url" == *127.0.0.1* || "$mqtt_broker_url" == *localhost* ]]; then
  mqtt_needs_host_gateway=true
  mqtt_broker_url="${mqtt_broker_url//127.0.0.1/host.docker.internal}"
  mqtt_broker_url="${mqtt_broker_url//localhost/host.docker.internal}"
fi

api_token="$(
  resolve_secret MY_T_API_TOKEN "TM_API_TOKEN API_TOKEN" || true
)"
generated_token=false
if [[ -z "$api_token" ]]; then
  api_token="$(openssl rand -hex 32)"
  generated_token=true
fi

timezone="$(
  resolve_secret TZ "" || printf 'UTC'
)"

# TeslaMate app version fallback for My T. Always prefer the currently running
# container over saved Companion metadata; otherwise upgrades preserve an old
# TESLAMATE_VERSION forever. Runtime capabilities also probe the private web UI.
teslamate_version=""
if [[ -n "${TESLAMATE_CONTAINER:-}" ]]; then
  tm_image="$(docker inspect "$TESLAMATE_CONTAINER" --format '{{.Config.Image}}' 2>/dev/null || true)"
  tm_tag_ref="${tm_image%@*}"
  tm_last_component="${tm_tag_ref##*/}"
  if [[ "$tm_last_component" == *:* ]]; then
    teslamate_version="${tm_last_component##*:}"
  fi
  if [[ ! "$teslamate_version" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
    teslamate_version=""
  fi
fi
if [[ -z "$teslamate_version" ]]; then
  teslamate_version="$(resolve_secret TESLAMATE_VERSION "" || true)"
fi
teslamate_web_url="$(resolve_secret TESLAMATE_WEB_URL "" || true)"
[[ -n "$teslamate_web_url" ]] || teslamate_web_url="http://teslamate:4000"

log "Config source: .env is optional; used compose config / containers / env when present."
log "DB host=${database_host} user=${database_user} name=${database_name}; MQTT=${mqtt_broker_url}"
if [[ -n "$teslamate_version" ]]; then
  log "Detected TeslaMate image tag for App version display: $teslamate_version"
fi

push_installation_id="${PUSH_INSTALLATION_ID:-$(read_env_value PUSH_INSTALLATION_ID "$ENV_FILE" || true)}"
push_relay_url="${PUSH_RELAY_URL:-$(read_env_value PUSH_RELAY_URL "$ENV_FILE" || true)}"
push_relay_secret="${PUSH_RELAY_SECRET:-$(read_env_value PUSH_RELAY_SECRET "$ENV_FILE" || true)}"

# Friend Together is configured by HostBox (or manually) in .env / the running
# companion container. Preserve it across the .env rewrite below — otherwise
# every update.sh install defaults FRIEND_TOGETHER_ENABLED to false.
normalize_friend_together_enabled() {
  local raw
  raw="$(printf '%s' "${1:-}" | tr "[:upper:]" "[:lower:]" | tr -d "[:space:]")"
  case "$raw" in
    true|1|yes|on) printf "true" ;;
    *) printf "false" ;;
  esac
}

friend_together_enabled_raw="${FRIEND_TOGETHER_ENABLED:-$(read_env_value FRIEND_TOGETHER_ENABLED "$ENV_FILE" || true)}"
friend_together_guest_origin="${FRIEND_TOGETHER_GUEST_ORIGIN:-$(read_env_value FRIEND_TOGETHER_GUEST_ORIGIN "$ENV_FILE" || true)}"
friend_together_state_path="${FRIEND_TOGETHER_STATE_PATH:-$(read_env_value FRIEND_TOGETHER_STATE_PATH "$ENV_FILE" || true)}"
if [[ -z "$friend_together_enabled_raw" || -z "$friend_together_guest_origin" || -z "$friend_together_state_path" ]]; then
  companion_cid=""
  if [[ -f "$COMPOSE_FILE" ]]; then
    companion_cid="$(
      docker compose --project-name "$COMPOSE_PROJECT" --env-file "$ENV_FILE" --file "$COMPOSE_FILE" ps -q companion 2>/dev/null || true
    )"
  fi
  if [[ -n "$companion_cid" ]]; then
    [[ -n "$friend_together_enabled_raw" ]] || friend_together_enabled_raw="$(container_env "$companion_cid" FRIEND_TOGETHER_ENABLED || true)"
    [[ -n "$friend_together_guest_origin" ]] || friend_together_guest_origin="$(container_env "$companion_cid" FRIEND_TOGETHER_GUEST_ORIGIN || true)"
    [[ -n "$friend_together_state_path" ]] || friend_together_state_path="$(container_env "$companion_cid" FRIEND_TOGETHER_STATE_PATH || true)"
  fi
fi
friend_together_enabled="$(normalize_friend_together_enabled "$friend_together_enabled_raw")"
# ETA share (1.10.59) is opt-in: preserve an explicit operator value across the
# .env rewrite, otherwise keep it off.
eta_share_enabled_raw="${ETA_SHARE_ENABLED:-$(read_env_value ETA_SHARE_ENABLED "$ENV_FILE" || true)}"
if [[ -z "$eta_share_enabled_raw" && -f "$COMPOSE_FILE" ]]; then
  eta_cid="$(docker compose --project-name "$COMPOSE_PROJECT" --env-file "$ENV_FILE" --file "$COMPOSE_FILE" ps -q companion 2>/dev/null || true)"
  [[ -z "$eta_cid" ]] || eta_share_enabled_raw="$(container_env "$eta_cid" ETA_SHARE_ENABLED || true)"
fi
eta_share_enabled="$(normalize_friend_together_enabled "$eta_share_enabled_raw")"
[[ -n "$friend_together_state_path" ]] || friend_together_state_path="/data/friend-together/state.json"
if [[ -n "$push_relay_url" && ! "$push_relay_url" =~ ^https:// ]]; then
  fail "PUSH_RELAY_URL must use HTTPS."
fi
push_values=0
[[ -n "$push_installation_id" ]] && push_values=$((push_values + 1))
[[ -n "$push_relay_url" ]] && push_values=$((push_values + 1))
[[ -n "$push_relay_secret" ]] && push_values=$((push_values + 1))
if [[ "$push_values" -ne 0 && "$push_values" -ne 3 ]]; then
  fail "Software push requires PUSH_INSTALLATION_ID, PUSH_RELAY_URL, and PUSH_RELAY_SECRET together."
fi

auth_probe_url="$(
  if [[ -n "$MY_T_AUTH_PROBE_URL" ]]; then
    printf '%s' "$MY_T_AUTH_PROBE_URL"
  else
    read_env_value AUTH_PROBE_URL "$ENV_FILE" || true
  fi
)"
if [[ -f "$CADDY_FILE" ]]; then
  api_hostname="$(
    awk '/^[[:space:]]*@api_host[[:space:]]+host[[:space:]]+/ {gsub(/"/, "", $3); print $3; exit}' "$CADDY_FILE"
  )"
  if [[ -z "$auth_probe_url" && -n "$api_hostname" ]]; then
    auth_probe_url="https://${api_hostname}/api/ping"
  fi
fi

if [[ "$generated_token" == true && -z "$auth_probe_url" ]]; then
  fail "No reusable TeslaMate API authentication was detected. Export MY_T_API_TOKEN=… (or API_TOKEN), put it in compose environment, or set MY_T_AUTH_PROBE_URL for the protected /api/ping endpoint. A TeslaMate .env file is optional."
fi

if [[ -n "$auth_probe_url" ]]; then
  unauthenticated_status="$(
    curl --silent --show-error --output /dev/null --write-out '%{http_code}' \
      "$auth_probe_url" || true
  )"
  if [[ "$unauthenticated_status" =~ ^2 ]]; then
    fail "The existing API authentication probe is publicly accessible. Protect /api/ping before installing the companion."
  fi
fi

log "Installing service files in $INSTALL_DIR"
# Capture the complete previous build context before copying any new files.
# This must live in the new installer: an older update.sh owns the first upgrade.
[[ -f "$SOURCE_DIR/install-source-transaction.sh" ]] || fail "Release package missing source rollback guard"
source "$SOURCE_DIR/install-source-transaction.sh"
myt_begin_source_transaction
install -d -m 0755 "$INSTALL_DIR"
if [[ "$SOURCE_DIR" != "$INSTALL_DIR" ]]; then
  install -m 0644 "$SOURCE_DIR/Dockerfile" "$INSTALL_DIR/Dockerfile"
  install -m 0644 "$SOURCE_DIR/go.mod" "$INSTALL_DIR/go.mod"
  if [[ -f "$SOURCE_DIR/go.sum" ]]; then
    install -m 0644 "$SOURCE_DIR/go.sum" "$INSTALL_DIR/go.sum"
  fi
  # Production sources required by Dockerfile (explicit list + glob so new files are not dropped).
  required_go=(
    main.go
    teslamate_version.go
    notification.go
    charging_notification.go
    navigation_notification.go
    parking_event_monitor.go
    visit_archive.go
    visit_history.go
    storage_policy.go
    lock_secure_notification.go
    push_subscribers.go
    friend_together.go
    mqtt_source.go
    mqtt_monitor_lifecycle.go
    sql_compatibility.go
  )
  for name in "${required_go[@]}"; do
    [[ -f "$SOURCE_DIR/$name" ]] || fail "Release package missing $name"
    install -m 0644 "$SOURCE_DIR/$name" "$INSTALL_DIR/$name"
  done
  shopt -s nullglob
  for go_file in "$SOURCE_DIR"/*.go; do
    install -m 0644 "$go_file" "$INSTALL_DIR/$(basename "$go_file")"
  done
  shopt -u nullglob
  [[ -d "$SOURCE_DIR/internal/friendtogether" ]] || fail "Release package missing internal/friendtogether"
  rm -rf "$INSTALL_DIR/internal"
  mkdir -p "$INSTALL_DIR/internal"
  cp -a "$SOURCE_DIR/internal/." "$INSTALL_DIR/internal/"
  install -m 0644 "$SOURCE_DIR/VERSION" "$INSTALL_DIR/VERSION"
  # Fail fast if build context is incomplete (HostBox shows only last ~6KB of SSH output).
  for name in "${required_go[@]}"; do
    [[ -f "$INSTALL_DIR/$name" ]] || fail "Install incomplete: $INSTALL_DIR/$name missing after copy"
  done
  [[ -f "$INSTALL_DIR/internal/friendtogether/http_service.go" ]] \
    || fail "Install incomplete: $INSTALL_DIR/internal/friendtogether missing after copy"
  log "Build context Go sources: $(ls -1 "$INSTALL_DIR"/*.go 2>/dev/null | xargs -n1 basename | tr '\n' ' ')"
  install -m 0755 "$SOURCE_DIR/install.sh" "$INSTALL_DIR/install.sh"
  install -m 0644 "$SOURCE_DIR/install-source-transaction.sh" "$INSTALL_DIR/install-source-transaction.sh"
  install -m 0755 "$SOURCE_DIR/update.sh" "$INSTALL_DIR/update.sh"
  install -m 0644 "$SOURCE_DIR/upgrade-policy.sh" "$INSTALL_DIR/upgrade-policy.sh"
  install -d -m 0755 "$INSTALL_DIR/hostbox"
  install -m 0644 "$SOURCE_DIR/hostbox/hostbox-catalog-signing-public.pem" "$INSTALL_DIR/hostbox/hostbox-catalog-signing-public.pem"
  if [[ -f "$SOURCE_DIR/uninstall.sh" ]]; then
    install -m 0755 "$SOURCE_DIR/uninstall.sh" "$INSTALL_DIR/uninstall.sh"
  fi
  if [[ -f "$SOURCE_DIR/backup.sh" ]]; then
    install -m 0755 "$SOURCE_DIR/backup.sh" "$INSTALL_DIR/backup.sh"
  fi
  if [[ -f "$SOURCE_DIR/restore.sh" ]]; then
    install -m 0755 "$SOURCE_DIR/restore.sh" "$INSTALL_DIR/restore.sh"
  fi
  if [[ -f "$SOURCE_DIR/storage-status.sh" ]]; then
    install -m 0755 "$SOURCE_DIR/storage-status.sh" "$INSTALL_DIR/storage-status.sh"
  fi
  if [[ -f "$SOURCE_DIR/scripts/myt-doctor.sh" ]]; then
    install -m 0755 "$SOURCE_DIR/scripts/myt-doctor.sh" "$INSTALL_DIR/myt-doctor.sh"
  fi
else
  log "Running from the installed directory; service source files are already current"
fi
# Always verify production sources before docker build (covers in-place reinstalls).
for name in main.go teslamate_version.go notification.go charging_notification.go navigation_notification.go \
  parking_event_monitor.go visit_archive.go visit_history.go storage_policy.go lock_secure_notification.go \
  push_subscribers.go friend_together.go mqtt_source.go mqtt_monitor_lifecycle.go sql_compatibility.go Dockerfile VERSION; do
  [[ -f "$INSTALL_DIR/$name" ]] || fail "Missing build file: $INSTALL_DIR/$name — re-run from a complete release package"
done
[[ -f "$INSTALL_DIR/internal/friendtogether/http_service.go" ]] \
  || fail "Missing build file: $INSTALL_DIR/internal/friendtogether/http_service.go — re-run from a complete release package"
if ! grep -qE '^COPY[[:space:]]+\*\.go' "$INSTALL_DIR/Dockerfile"; then
  for go_file in "$INSTALL_DIR"/*.go; do
    base="$(basename "$go_file")"
    [[ "$base" == *_test.go ]] && continue
    grep -qF "$base" "$INSTALL_DIR/Dockerfile" \
      || fail "Dockerfile does not COPY $base — cannot build Companion $VERSION"
  done
fi
# Always refresh doctor when present in source (also on in-place reinstall).
if [[ -f "$SOURCE_DIR/scripts/myt-doctor.sh" ]]; then
  install -m 0755 "$SOURCE_DIR/scripts/myt-doctor.sh" "$INSTALL_DIR/myt-doctor.sh"
elif [[ -f "$SOURCE_DIR/myt-doctor.sh" ]]; then
  install -m 0755 "$SOURCE_DIR/myt-doctor.sh" "$INSTALL_DIR/myt-doctor.sh"
fi

umask 077
{
  printf 'DATABASE_PASS=%s\n' "$database_pass"
  printf 'MYT_ROAD_HISTORY=%s\n' "$road_history"
  printf 'DATABASE_USER=%s\n' "$database_user"
  printf 'DATABASE_NAME=%s\n' "$database_name"
  printf 'DATABASE_HOST=%s\n' "$database_host"
  printf 'MQTT_BROKER_URL=%s\n' "$mqtt_broker_url"
  printf 'MQTT_NAMESPACE=%s\n' "$mqtt_namespace"
  printf 'DATABASE_MAX_OPEN_CONNS=%s\n' "${database_max_open_conns:-8}"
  printf 'DATABASE_MAX_IDLE_CONNS=%s\n' "${database_max_idle_conns:-2}"
  printf 'DATABASE_CONN_MAX_IDLE_TIME=%s\n' "${database_conn_max_idle_time:-5m}"
  printf 'DATABASE_CONN_MAX_LIFETIME=%s\n' "${database_conn_max_lifetime:-30m}"
  printf 'MY_T_API_TOKEN=%s\n' "$api_token"
  printf 'AUTH_PROBE_URL=%s\n' "$auth_probe_url"
  printf 'TZ=%s\n' "$timezone"
  printf 'TESLAMATE_NETWORK=%s\n' "$database_network"
  printf 'TESLAMATE_VERSION=%s\n' "$teslamate_version"
  printf 'TESLAMATE_WEB_URL=%s\n' "$teslamate_web_url"
  printf 'PUSH_INSTALLATION_ID=%s\n' "$push_installation_id"
  printf 'PUSH_RELAY_URL=%s\n' "$push_relay_url"
  printf 'PUSH_RELAY_SECRET=%s\n' "$push_relay_secret"
  printf 'FRIEND_TOGETHER_ENABLED=%s\n' "$friend_together_enabled"
  printf 'FRIEND_TOGETHER_GUEST_ORIGIN=%s\n' "$friend_together_guest_origin"
  printf 'FRIEND_TOGETHER_STATE_PATH=%s\n' "$friend_together_state_path"
  printf 'ETA_SHARE_ENABLED=%s\n' "$eta_share_enabled"
} > "$ENV_FILE"
chmod 0600 "$ENV_FILE"

# Escape values for YAML double-quoted strings
yaml_escape() {
  printf '%s' "$1" | sed 's/\\/\\\\/g; s/"/\\"/g'
}

# When MQTT is on the host (HostBox system mosquitto), Docker needs host-gateway.
# Write compose carefully: extra_hosts must be its own YAML block ending with newline
# before "environment:" (1.10.11 glued lines → go-yaml "did not find expected key").
{
  cat <<YAML
services:
  companion:
    build: .
    image: myt/companion:${VERSION}
    restart: unless-stopped
    init: true
    cpus: 1.0
    mem_limit: 512m
    pids_limit: 256
    read_only: true
    cap_drop:
      - ALL
    security_opt:
      - no-new-privileges:true
    tmpfs:
      - /tmp:size=16m,mode=1777
YAML
  if [[ "$mqtt_needs_host_gateway" == true ]]; then
    cat <<'YAML'
    extra_hosts:
      - "host.docker.internal:host-gateway"
YAML
  fi
  cat <<YAML
    environment:
      DATABASE_USER: "$(yaml_escape "$database_user")"
      DATABASE_PASS: \${DATABASE_PASS}
      DATABASE_NAME: "$(yaml_escape "$database_name")"
      DATABASE_HOST: "$(yaml_escape "$database_host")"
      MYT_ROAD_HISTORY: "\${MYT_ROAD_HISTORY-readonly}"
      PGOPTIONS: -c default_transaction_read_only=on
      API_TOKEN: \${MY_T_API_TOKEN}
      AUTH_PROBE_URL: \${AUTH_PROBE_URL:-}
      TZ: \${TZ:-UTC}
      MQTT_BROKER_URL: "$(yaml_escape "$mqtt_broker_url")"
      MQTT_NAMESPACE: \${MQTT_NAMESPACE:-}
      DATABASE_MAX_OPEN_CONNS: \${DATABASE_MAX_OPEN_CONNS:-8}
      DATABASE_MAX_IDLE_CONNS: \${DATABASE_MAX_IDLE_CONNS:-2}
      DATABASE_CONN_MAX_IDLE_TIME: \${DATABASE_CONN_MAX_IDLE_TIME:-5m}
      DATABASE_CONN_MAX_LIFETIME: \${DATABASE_CONN_MAX_LIFETIME:-30m}
      TESLAMATE_VERSION: \${TESLAMATE_VERSION:-}
      TESLAMATE_WEB_URL: \${TESLAMATE_WEB_URL:-http://teslamate:4000}
      PUSH_INSTALLATION_ID: \${PUSH_INSTALLATION_ID:-}
      PUSH_RELAY_URL: \${PUSH_RELAY_URL:-}
      PUSH_RELAY_SECRET: \${PUSH_RELAY_SECRET:-}
      PUSH_STATE_PATH: /data/software-notifications.json
      PARKING_EVENT_STATE_PATH: /data/parking-events.json
      PARKING_EVENT_RETENTION_DAYS: \${PARKING_EVENT_RETENTION_DAYS:-0}
      VISIT_HISTORY_ENABLED: \${VISIT_HISTORY_ENABLED:-true}
      PARKING_EVENT_MAX_EVENTS: \${PARKING_EVENT_MAX_EVENTS:-50000}
      FRIEND_TOGETHER_ENABLED: \${FRIEND_TOGETHER_ENABLED:-false}
      FRIEND_TOGETHER_GUEST_ORIGIN: \${FRIEND_TOGETHER_GUEST_ORIGIN:-}
      FRIEND_TOGETHER_STATE_PATH: \${FRIEND_TOGETHER_STATE_PATH:-/data/friend-together/state.json}
      ETA_SHARE_ENABLED: \${ETA_SHARE_ENABLED:-false}
    ports:
      - "127.0.0.1:8083:8080"
    volumes:
      - notification-state:/data
    healthcheck:
      test: ["CMD", "/app/states-api", "-healthcheck"]
      interval: 30s
      timeout: 5s
      retries: 3
      start_period: 10s
    logging:
      driver: json-file
      options:
        max-size: "10m"
        max-file: "3"
    networks:
      - teslamate

volumes:
  notification-state:

networks:
  teslamate:
    external: true
    name: \${TESLAMATE_NETWORK}
YAML
} > "$COMPOSE_FILE"

log "Building and starting the read-only monitor"
log "Build context check: $(ls -1 "$INSTALL_DIR"/lock_secure_notification.go "$INSTALL_DIR"/main.go "$INSTALL_DIR"/Dockerfile 2>&1 | tr '\n' ' ')"
if ! docker compose \
  --project-name "$COMPOSE_PROJECT" \
  --env-file "$ENV_FILE" \
  --file "$COMPOSE_FILE" \
  build --progress=plain companion 2>&1; then
  log "ERROR: docker compose build failed. Context files:"
  ls -la "$INSTALL_DIR"/*.go "$INSTALL_DIR"/Dockerfile "$INSTALL_DIR"/VERSION 2>&1 || true
  fail "docker compose build failed for myt/companion:${VERSION} (see plain build log above)"
fi
docker compose \
  --project-name "$COMPOSE_PROJECT" \
  --env-file "$ENV_FILE" \
  --file "$COMPOSE_FILE" \
  up -d companion

for _ in $(seq 1 90); do
  if curl --fail --silent --show-error http://127.0.0.1:8083/api/healthz >/dev/null; then
    break
  fi
  sleep 1
done
if ! curl --fail --silent --show-error http://127.0.0.1:8083/api/healthz >/dev/null; then
  log "ERROR: companion unhealthy. Recent logs:"
  docker compose --project-name "$COMPOSE_PROJECT" --env-file "$ENV_FILE" --file "$COMPOSE_FILE" \
    logs --tail 50 companion 2>&1 || true
  fail "The monitor did not become healthy."
fi

proxy_ready=false
if [[ -f "$CADDY_FILE" ]] && command -v caddy >/dev/null 2>&1; then
  missing_owner_api=true
  grep -qF '@my_t_owner_api path /api/companion/*' "$CADDY_FILE" && missing_owner_api=false
  missing_states=true
  missing_parking_events=true
  missing_companion_status=true
  missing_tire_history=true
  missing_parking_temperature_history=true
  missing_capabilities=true
  missing_current_drive=true
  missing_push_history=true
  # Broad notifications/* covers software-update + Live Activity status routes
  missing_notifications=true
  missing_friend_owner=true
  grep -qE 'cars/.*/states|parking_states|my_t_parking_states' "$CADDY_FILE" && missing_states=false
  grep -qE 'parking-events|my_t_parking_events' "$CADDY_FILE" && missing_parking_events=false
  grep -qE 'companion-status|my_t_companion_status' "$CADDY_FILE" && missing_companion_status=false
  grep -qE 'tire-pressure-history|my_t_tire_history' "$CADDY_FILE" && missing_tire_history=false
  grep -qE 'parking-temperature-history|my_t_parking_temperature_history' "$CADDY_FILE" && missing_parking_temperature_history=false
  grep -qE 'api/v1/capabilities|parking_capabilities|my_t_parking_capabilities' "$CADDY_FILE" && missing_capabilities=false
  grep -qE 'current-drive|my_t_current_drive' "$CADDY_FILE" && missing_current_drive=false
  grep -qE 'push-history|my_t_push_history' "$CADDY_FILE" && missing_push_history=false
  # Accept either broad notifications matcher or explicit software + live-activity paths
  if grep -qE 'my_t_notifications|path_regexp.*notifications/|notifications/\.\*' "$CADDY_FILE" \
    || { grep -qE 'software-update/(status|pair)|my_t_software_push' "$CADDY_FILE" \
      && grep -qE 'live-activity|charging-live-activity|navigation-live-activity' "$CADDY_FILE"; }; then
    missing_notifications=false
  fi
  grep -qE 'friend-together|my_t_friend_owner' "$CADDY_FILE" && missing_friend_owner=false

  if [[ "$missing_owner_api" == true || "$missing_states" == true || "$missing_parking_events" == true || "$missing_companion_status" == true || "$missing_tire_history" == true || "$missing_parking_temperature_history" == true || "$missing_capabilities" == true || "$missing_current_drive" == true || "$missing_push_history" == true || "$missing_notifications" == true || "$missing_friend_owner" == true ]]; then
    route_anchor="$(grep -nE '^[[:space:]]*handle[[:space:]]+@(teslamate_api|api)' "$CADDY_FILE" | head -n 1 | cut -d: -f1 || true)"
    if [[ -z "$route_anchor" ]]; then
      fail "Service is healthy, but the Caddy API route location could not be detected. Add the routes from Caddyfile.snippet manually."
    fi
    backup="$CADDY_FILE.before-my-t-companion.$(date +%Y%m%d-%H%M%S)"
    cp "$CADDY_FILE" "$backup"
    route_file="$(mktemp)"
    printf '\t# BEGIN MY T VPS COMPANION\n' > "$route_file"
    if [[ "$missing_owner_api" == true ]]; then
      cat >> "$route_file" <<'CADDY'
	@my_t_owner_api path /api/companion/*
	handle @my_t_owner_api {
		reverse_proxy 127.0.0.1:8083
	}

CADDY
    fi
    if [[ "$missing_states" == true ]]; then
      cat >> "$route_file" <<'CADDY'
	@my_t_parking_states path_regexp my_t_parking_states ^/api/v1/cars/[0-9]+/states$
	handle @my_t_parking_states {
		reverse_proxy 127.0.0.1:8083
	}

CADDY
    fi
    if [[ "$missing_parking_events" == true ]]; then
      cat >> "$route_file" <<'CADDY'
	@my_t_parking_events path_regexp my_t_parking_events ^/api/v1/cars/[0-9]+/parking-events$
	handle @my_t_parking_events {
		reverse_proxy 127.0.0.1:8083
	}

CADDY
    fi
    if [[ "$missing_companion_status" == true ]]; then
      cat >> "$route_file" <<'CADDY'
	@my_t_companion_status path_regexp my_t_companion_status ^/api/v1/cars/[0-9]+/companion-status$
	handle @my_t_companion_status {
		reverse_proxy 127.0.0.1:8083
	}

CADDY
    fi
    if [[ "$missing_tire_history" == true ]]; then
      cat >> "$route_file" <<'CADDY'
	@my_t_tire_history path_regexp my_t_tire_history ^/api/v1/cars/[0-9]+/tire-pressure-history$
	handle @my_t_tire_history {
		reverse_proxy 127.0.0.1:8083
	}

CADDY
    fi
    if [[ "$missing_parking_temperature_history" == true ]]; then
      cat >> "$route_file" <<'CADDY'
	@my_t_parking_temperature_history path_regexp my_t_parking_temperature_history ^/api/v1/cars/[0-9]+/parking-temperature-history$
	handle @my_t_parking_temperature_history {
		reverse_proxy 127.0.0.1:8083
	}

CADDY
    fi
    if [[ "$missing_current_drive" == true ]]; then
      cat >> "$route_file" <<'CADDY'
	@my_t_current_drive path_regexp my_t_current_drive ^/api/v1/cars/[0-9]+/navigation/current-drive$
	handle @my_t_current_drive {
		reverse_proxy 127.0.0.1:8083
	}

CADDY
    fi
    if [[ "$missing_push_history" == true ]]; then
      cat >> "$route_file" <<'CADDY'
	@my_t_push_history path_regexp my_t_push_history ^/api/v1/cars/[0-9]+/navigation/push-history$
	handle @my_t_push_history {
		reverse_proxy 127.0.0.1:8083
	}

CADDY
    fi
    if [[ "$missing_capabilities" == true ]]; then
      cat >> "$route_file" <<'CADDY'
	@my_t_parking_capabilities path /api/v1/capabilities
	handle @my_t_parking_capabilities {
		reverse_proxy 127.0.0.1:8083
	}

CADDY
    fi
    if [[ "$missing_notifications" == true ]]; then
      cat >> "$route_file" <<'CADDY'
	@my_t_notifications path_regexp my_t_notifications ^/api/v1/notifications/
	handle @my_t_notifications {
		reverse_proxy 127.0.0.1:8083
	}

CADDY
    fi
    if [[ "$missing_friend_owner" == true ]]; then
      cat >> "$route_file" <<'CADDY'
	@my_t_friend_owner path /api/v1/friend-together/*
	handle @my_t_friend_owner {
		reverse_proxy 127.0.0.1:8083
	}

CADDY
    fi
    printf '\t# END MY T VPS COMPANION\n\n' >> "$route_file"
    awk -v line="$route_anchor" -v insert="$route_file" '
      NR == line {
        while ((getline value < insert) > 0) print value
        close(insert)
      }
      { print }
    ' "$CADDY_FILE" > "$CADDY_FILE.new"
    mv "$CADDY_FILE.new" "$CADDY_FILE"
    chmod 0644 "$CADDY_FILE"
    rm -f "$route_file"

    if ! caddy validate --config "$CADDY_FILE"; then
      cp "$backup" "$CADDY_FILE"
      chmod 0644 "$CADDY_FILE"
      fail "Caddy validation failed; the original configuration was restored."
    fi
    if ! systemctl reload caddy; then
      cp "$backup" "$CADDY_FILE"
      chmod 0644 "$CADDY_FILE"
      systemctl reload caddy || true
      fail "Caddy reload failed; the original configuration was restored."
    fi
    log "Missing VPS Companion Caddy routes installed; backup: $backup"
  else
    log "All VPS Companion Caddy routes are already installed"
  fi
  proxy_ready=true
else
  log "No supported system Caddy installation detected"
fi

capabilities="$(
  curl --fail --silent --show-error \
    -H "Authorization: Bearer $api_token" \
    http://127.0.0.1:8083/api/companion/v1/capabilities
)"
printf '%s' "$capabilities" | grep -q '"parking_state_history"' \
  || fail "Capability verification failed."
printf '%s' "$capabilities" | grep -q '"current_drive_trajectory"' \
  || fail "Current-drive capability verification failed."
printf '%s' "$capabilities" | grep -q '"vehicle_software_update_events"' \
  || fail "Software-update capability verification failed."

# --- Wire Companion into the same URL My T already uses for TeslaMateAPI ---
# Does NOT modify TeslaMateAPI software — only front reverse-proxy path rules
# (system Caddy, docker Caddyfile in TESLAMATE_DIR, or host-edge on the API port).

setup_docker_teslamate_caddy_routes() {
  local caddyfile="$TESLAMATE_DIR/Caddyfile"
  [[ -f "$caddyfile" ]] || return 1
  grep -qE 'teslamateapi|/api/\*' "$caddyfile" 2>/dev/null || return 1
  local caddy_id
  caddy_id="$(find_compose_service_id caddy || true)"
  if [[ -z "$caddy_id" ]]; then
    log "TeslaMate docker Caddy is not running; leaving port 8083 loopback-only"
    return 1
  fi
  if ! docker inspect "$caddy_id" \
    --format '{{range $name, $_ := .NetworkSettings.Networks}}{{$name}}{{"\n"}}{{end}}' 2>/dev/null \
    | grep -qx "$database_network"; then
    log "TeslaMate docker Caddy does not share $database_network; refusing to expose port 8083"
    return 1
  fi

  local needs_capabilities=true
  local needs_owner_api=true
  grep -qF '@my_t_owner_api path /api/companion/*' "$caddyfile" 2>/dev/null && needs_owner_api=false
  local needs_parking=true
  local needs_companion_status=true
  local needs_tire_history=true
  local needs_parking_temperature_history=true
  local needs_navigation=true
  local needs_notifications=true
  local needs_friend_owner=true
  local needs_upstream_migration=false
  grep -qE 'api/v1/capabilities|my_t_parking_capabilities|my_t_capabilities' "$caddyfile" 2>/dev/null && needs_capabilities=false
  grep -qE 'my_t_parking|parking-events' "$caddyfile" 2>/dev/null && needs_parking=false
  grep -qE 'companion-status|my_t_companion_status' "$caddyfile" 2>/dev/null && needs_companion_status=false
  grep -qE 'tire-pressure-history|my_t_tire_history' "$caddyfile" 2>/dev/null && needs_tire_history=false
  grep -qE 'parking-temperature-history|my_t_parking_temperature_history' "$caddyfile" 2>/dev/null && needs_parking_temperature_history=false
  grep -qE 'my_t_nav|navigation/current-drive' "$caddyfile" 2>/dev/null && needs_navigation=false
  grep -qE 'my_t_push|api/v1/notifications/' "$caddyfile" 2>/dev/null && needs_notifications=false
  grep -qE 'friend-together|my_t_friend_owner' "$caddyfile" 2>/dev/null && needs_friend_owner=false
  if grep -qF 'host.docker.internal:8083' "$caddyfile" 2>/dev/null; then
    needs_upstream_migration=true
  fi
  if [[ "$needs_owner_api" == false && "$needs_capabilities" == false && "$needs_parking" == false &&
        "$needs_companion_status" == false &&
        "$needs_tire_history" == false &&
        "$needs_parking_temperature_history" == false &&
        "$needs_navigation" == false && "$needs_notifications" == false &&
        "$needs_friend_owner" == false &&
        "$needs_upstream_migration" == false ]]; then
    log "TeslaMate docker Caddyfile already has Companion routes on the shared Docker network"
    return 0
  fi

  local backup="$caddyfile.before-my-t-companion.$(date +%Y%m%d-%H%M%S)"
  cp "$caddyfile" "$backup"
  if [[ "$needs_upstream_migration" == true ]]; then
    sed -i.bak 's#host\.docker\.internal:8083#companion:8080#g' "$caddyfile"
    rm -f "$caddyfile.bak"
    log "Migrated docker Caddy Companion upstream to the shared Docker network"
  fi

  # Insert Companion path rules before first reverse_proxy /api (HostBox / generic docker Caddy).
  local insert
  insert="$(mktemp)"
  : > "$insert"
  if [[ "$needs_owner_api" == true || "$needs_capabilities" == true || "$needs_parking" == true ||
        "$needs_companion_status" == true ||
        "$needs_tire_history" == true ||
        "$needs_parking_temperature_history" == true ||
        "$needs_navigation" == true || "$needs_notifications" == true ||
        "$needs_friend_owner" == true ]]; then
    cat >> "$insert" <<'CADDY'
  # BEGIN MY T VPS COMPANION (docker edge → shared-network companion)
CADDY
  fi
  if [[ "$needs_owner_api" == true ]]; then
    cat >> "$insert" <<'CADDY'
  @my_t_owner_api path /api/companion/*
  handle @my_t_owner_api {
    reverse_proxy companion:8080
  }

CADDY
  fi
  if [[ "$needs_capabilities" == true ]]; then
    cat >> "$insert" <<'CADDY'
  @my_t_capabilities path /api/v1/capabilities
  handle @my_t_capabilities {
    reverse_proxy companion:8080
  }
CADDY
  fi
  if [[ "$needs_parking" == true ]]; then
    cat >> "$insert" <<'CADDY'
  @my_t_parking path_regexp my_t_park ^/api/v1/cars/[0-9]+/(states|parking-events)$
  handle @my_t_parking {
    reverse_proxy companion:8080
  }
CADDY
  fi
  if [[ "$needs_companion_status" == true ]]; then
    cat >> "$insert" <<'CADDY'
  @my_t_companion_status path_regexp my_t_companion_status ^/api/v1/cars/[0-9]+/companion-status$
  handle @my_t_companion_status {
    reverse_proxy companion:8080
  }
CADDY
  fi
  if [[ "$needs_tire_history" == true ]]; then
    cat >> "$insert" <<'CADDY'
  @my_t_tire_history path_regexp my_t_tire_history ^/api/v1/cars/[0-9]+/tire-pressure-history$
  handle @my_t_tire_history {
    reverse_proxy companion:8080
  }
CADDY
  fi
  if [[ "$needs_parking_temperature_history" == true ]]; then
    cat >> "$insert" <<'CADDY'
  @my_t_parking_temperature_history path_regexp my_t_parking_temperature_history ^/api/v1/cars/[0-9]+/parking-temperature-history$
  handle @my_t_parking_temperature_history {
    reverse_proxy companion:8080
  }
CADDY
  fi
  if [[ "$needs_navigation" == true ]]; then
    cat >> "$insert" <<'CADDY'
  @my_t_nav path_regexp my_t_nav ^/api/v1/cars/[0-9]+/navigation/(current-drive|push-history)$
  handle @my_t_nav {
    reverse_proxy companion:8080
  }
CADDY
  fi
  if [[ "$needs_notifications" == true ]]; then
    cat >> "$insert" <<'CADDY'
  @my_t_push path_regexp my_t_push ^/api/v1/notifications/
  handle @my_t_push {
    reverse_proxy companion:8080
  }
CADDY
  fi
  if [[ "$needs_friend_owner" == true ]]; then
    cat >> "$insert" <<'CADDY'
  @my_t_friend_owner path /api/v1/friend-together/*
  handle @my_t_friend_owner {
    reverse_proxy companion:8080
  }
CADDY
  fi
  if [[ -s "$insert" ]]; then
    cat >> "$insert" <<'CADDY'
  # END MY T VPS COMPANION

CADDY
    awk -v insert="$insert" '
      BEGIN { inserted=0 }
      /reverse_proxy \/api/ && !inserted {
        while ((getline line < insert) > 0) print line
        close(insert)
        inserted=1
      }
      { print }
    ' "$caddyfile" > "$caddyfile.new"
    mv "$caddyfile.new" "$caddyfile"
  fi
  rm -f "$insert"
  if ! grep -qF '@my_t_owner_api path /api/companion/*' "$caddyfile" 2>/dev/null ||
     ! grep -qE 'api/v1/capabilities|my_t_parking_capabilities|my_t_capabilities' "$caddyfile" 2>/dev/null ||
     ! grep -qE 'my_t_parking|parking-events' "$caddyfile" 2>/dev/null ||
     ! grep -qE 'companion-status|my_t_companion_status' "$caddyfile" 2>/dev/null ||
     ! grep -qE 'tire-pressure-history|my_t_tire_history' "$caddyfile" 2>/dev/null ||
     ! grep -qE 'parking-temperature-history|my_t_parking_temperature_history' "$caddyfile" 2>/dev/null ||
     ! grep -qE 'my_t_nav|navigation/current-drive' "$caddyfile" 2>/dev/null ||
     ! grep -qE 'my_t_push|api/v1/notifications/' "$caddyfile" 2>/dev/null ||
     grep -qF 'reverse_proxy host.docker.internal:8083' "$caddyfile" 2>/dev/null; then
    cp "$backup" "$caddyfile"
    log "Docker Caddy routes could not be patched safely; restored $backup"
    return 1
  fi
  if ! (cd "$TESLAMATE_DIR" && docker compose up -d caddy >/dev/null && docker compose restart caddy >/dev/null); then
    cp "$backup" "$caddyfile"
    (cd "$TESLAMATE_DIR" && docker compose restart caddy >/dev/null 2>&1) || true
    log "Docker Caddy restart failed; restored $backup"
    return 1
  fi
  log "Patched $caddyfile (backup $backup); Companion stays loopback-only on port 8083 and Caddy uses companion:8080"
  return 0
}

# Put a thin edge on the public API host port so My T keeps the same base_url.
# TeslaMateAPI stays stock; only host port mapping moves to loopback + edge.
setup_api_port_edge() {
  local compose="$TESLAMATE_DIR/docker-compose.yml"
  [[ -f "$compose" ]] || return 1

  local host_port=""
  # Prefer teslamateapi service port mapping (HostBox: "8081:8080", docs: "8080:8080")
  host_port="$(
    sed -n '/teslamateapi:/,/^  [a-zA-Z]/p' "$compose" 2>/dev/null \
      | grep -E '[0-9.]+:[0-9]+:8080|[0-9]+:8080' | head -n 1 \
      | sed -E 's/.*"([0-9.]+):([0-9]+):8080".*/\2/; t; s/.*"([0-9]+):8080".*/\1/; t; s/.*:([0-9]+):8080.*/\1/; t; s/.*[^0-9]([0-9]+):8080.*/\1/' \
      || true
  )"
  host_port="$(printf '%s' "$host_port" | tr -cd '0-9')"
  if [[ -z "$host_port" ]]; then
    if grep -qE '8081:8080' "$compose"; then host_port=8081
    elif grep -qE '[" ]8080:8080' "$compose"; then host_port=8080
    else
      log "Could not detect TeslaMateAPI host port in $compose"
      return 1
    fi
  fi

  # 18081 is the *internal* loopback slot used after an edge is created.
  # A previous failed upgrade often leaves TeslaMateAPI published on :18081.
  # Treating that leftover as the public My T port makes edge + API bind the
  # same port; capabilities then hit stock TeslaMateAPI (404) and update dies.
  if [[ "$host_port" == "18081" ]]; then
    log "TeslaMateAPI is on leftover :18081 — restoring public :8081 before any edge"
    host_port=8081
    sed -i.bak -E \
      's/"127\.0\.0\.1:18081:8080"/"8081:8080"/g; s/"0\.0\.0\.0:18081:8080"/"8081:8080"/g; s/"18081:8080"/"8081:8080"/g' \
      "$compose"
    rm -f "$compose.bak"
    (cd "$TESLAMATE_DIR" && docker compose up -d teslamateapi 2>/dev/null) || true
    sleep 2
  fi

  local internal_port=18081
  log "Configuring unified edge on public API port :$host_port (API loopback :$internal_port)"

  local backup="$compose.before-my-t-companion.$(date +%Y%m%d-%H%M%S)"
  cp "$compose" "$backup"

  # Point published API mapping at loopback internal port so edge can own :host_port.
  if grep -qE "127\.0\.0\.1:${internal_port}:8080|\"${internal_port}:8080\"" "$compose"; then
    log "API already on loopback :$internal_port"
  else
    # Replace 8081:8080 or 0.0.0.0:8081:8080 style under file (best-effort)
    sed -i.bak -E \
      "s/\"?([0-9.]+:)?${host_port}:8080\"?/\"127.0.0.1:${internal_port}:8080\"/g" \
      "$compose"
    rm -f "$compose.bak"
  fi

  install -d -m 0755 "$INSTALL_DIR/edge"
  cat > "$INSTALL_DIR/edge/Caddyfile" <<CADDY
# Unified My T entry — same port as before. Stock TeslaMateAPI is not modified.
:${host_port} {
	@my_t_owner_api path /api/companion/*
	handle @my_t_owner_api {
		reverse_proxy 127.0.0.1:8083
	}
	@my_t_companion path_regexp my_t_companion ^/api/v1/(capabilities|cars/[0-9]+/states|cars/[0-9]+/parking-events|cars/[0-9]+/companion-status|cars/[0-9]+/tire-pressure-history|cars/[0-9]+/parking-temperature-history|cars/[0-9]+/navigation/current-drive|cars/[0-9]+/navigation/push-history|notifications/.*|friend-together/.*)\$
	handle @my_t_companion {
		reverse_proxy 127.0.0.1:8083
	}
	handle {
		reverse_proxy 127.0.0.1:${internal_port}
	}
}
CADDY

  cat > "$INSTALL_DIR/edge/docker-compose.yml" <<YAML
services:
  my-t-api-edge:
    image: caddy:2.8-alpine
    restart: unless-stopped
    network_mode: host
    volumes:
      - ./Caddyfile:/etc/caddy/Caddyfile:ro
YAML

  (cd "$TESLAMATE_DIR" && docker compose up -d 2>&1 | tail -15) || true
  docker compose --project-name my-t-api-edge --file "$INSTALL_DIR/edge/docker-compose.yml" up -d 2>&1 | tail -15 \
    || fail "Failed to start API edge on :$host_port"

  # Verify local edge (what phones hit as http://IP:host_port)
  local ok=false
  for _ in $(seq 1 15); do
    if curl --fail --silent --show-error \
      -H "Authorization: Bearer $api_token" \
      "http://127.0.0.1:${host_port}/api/companion/v1/capabilities" 2>/dev/null \
      | grep -q 'my-t-companion\|parking_state_history'; then
      ok=true
      break
    fi
    sleep 2
  done
  if [[ "$ok" != true ]]; then
    log "Edge on :$host_port did not serve Companion capabilities — restoring $backup (not fatal)"
    if [[ -f "$backup" ]]; then
      cp "$backup" "$compose"
      (cd "$TESLAMATE_DIR" && docker compose up -d teslamateapi 2>/dev/null) || true
    fi
    (cd "$INSTALL_DIR/edge" && docker compose down 2>/dev/null) || true
    docker rm -f my-t-api-edge-my-t-api-edge-1 my-t-api-edge 2>/dev/null || true
    return 1
  fi

  # Persist for HostBox / reinstall
  {
    printf 'MY_T_PUBLIC_API_PORT=%s\n' "$host_port"
    printf 'MY_T_API_LOOPBACK_PORT=%s\n' "$internal_port"
  } >> "$ENV_FILE"

  log "Unified edge ready: My T base_url stays http://<host>:${host_port} (same as API before)"
  printf -v MY_T_BASE_URL 'http://127.0.0.1:%s' "$host_port"
  return 0
}

if [[ "$proxy_ready" != true ]]; then
  if setup_docker_teslamate_caddy_routes; then
    # Verify via docker host port 80 if present, else fall through to api-port edge
    if curl --fail --silent --show-error \
      -H "Authorization: Bearer $api_token" \
      http://127.0.0.1/api/companion/v1/capabilities 2>/dev/null \
      | grep -q 'my-t-companion\|parking_state_history'; then
      proxy_ready=true
      MY_T_BASE_URL="${MY_T_BASE_URL:-http://127.0.0.1}"
      log "Docker Caddy (:80) serves Companion on the public site"
    else
      log "Docker Caddy routes written; verifying via API port edge if needed"
    fi
  fi
fi

# Tunnel / HostBox sidecar: Companion is already the My T enhancement
# endpoint on loopback :8083. Do not hijack TeslaMateAPI onto :18081.
# Only skip the public edge when the phone URL is :8083 or cloudflared is
# in front. A LAN My T base_url of :8081 plus a live :8083 is NOT sidecar —
# HostBox used to skip the edge and My T showed 未安装或未接入.
if [[ "$proxy_ready" != true ]]; then
  if curl --fail --silent --show-error \
    -H "Authorization: Bearer $api_token" \
    "http://127.0.0.1:8083/api/companion/v1/capabilities" 2>/dev/null \
    | grep -q 'my-t-companion\|parking_state_history'; then
    sidecar_url=false
    [[ "${MY_T_BASE_URL:-}" == *":8083"* ]] && sidecar_url=true
    if [[ "$sidecar_url" == true ]] \
      || systemctl is-active --quiet cloudflared 2>/dev/null \
      || pgrep -x cloudflared >/dev/null 2>&1; then
      proxy_ready=true
      MY_T_BASE_URL="${MY_T_BASE_URL:-http://127.0.0.1:8083}"
      log "Companion :8083 already serves capabilities — skipping public API edge (tunnel/sidecar)"
    else
      log "Companion :8083 is healthy, but My T uses ${MY_T_BASE_URL:-:8081} — still need a public API edge"
    fi
  fi
fi

if [[ "$proxy_ready" != true ]]; then
  if setup_api_port_edge; then
    proxy_ready=true
  fi
fi

if [[ "$proxy_ready" != true ]]; then
  if [[ -n "$MY_T_BASE_URL" ]]; then
    public_capabilities_url="${MY_T_BASE_URL%/}/api/companion/v1/capabilities"
    curl_args=(--fail --silent --show-error)
    if [[ -n "$MY_T_AUTH_HEADER" ]]; then
      curl_args+=(-H "$MY_T_AUTH_HEADER")
    else
      curl_args+=(-H "Authorization: Bearer $api_token")
    fi
    if curl "${curl_args[@]}" "$public_capabilities_url" 2>/dev/null \
      | grep -q 'my-t-companion\|parking_state_history'; then
      proxy_ready=true
      log "Unified My T endpoint verified: $public_capabilities_url"
    else
      fail "MY_T_BASE_URL set but capabilities not reachable: $public_capabilities_url"
    fi
  fi
fi

if [[ "$proxy_ready" != true ]]; then
  printf '\n'
  log "Companion process is healthy on 127.0.0.1:8083, but phone My T needs the same URL as the API."
  log "Automatic edge setup failed. Either:"
  log "  1) Install/fix Caddy or Tunnel and add Caddyfile.snippet / nginx.snippet.conf"
  log "  2) Rerun: sudo MY_T_BASE_URL=\"http://YOUR_IP:8081\" $INSTALL_DIR/install.sh"
  fail "My T cannot use Companion until the API URL serves /api/companion/v1/capabilities."
fi

log "Installation complete (version $VERSION) — Companion is reachable on the My T API URL"
if [[ "$generated_token" == true ]]; then
  printf '\nUse this bearer token in the My T TeslaMate API connection:\n%s\n\n' "$api_token"
else
  log "The existing TeslaMate API authentication remains unchanged (same token for Companion)"
fi
log "In My T: keep the same base_url and Token; pull to refresh — 扩展 should show as available."
