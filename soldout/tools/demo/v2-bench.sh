#!/usr/bin/env bash
# Отдельный lite-стенд на каждый прогон. Вызывать из WSL.
set -euo pipefail

mode=${1:?укажите smoke, baseline или storm}
case "$mode" in smoke|baseline|storm) ;; *) echo "неизвестный режим: $mode" >&2; exit 2 ;; esac
destination=${2:?укажите новый каталог артефактов}
rate=${V2_RATE:-5}
seconds=${V2_SECONDS:-180}
require_step=1
if [[ "$mode" == smoke ]]; then seconds=${V2_SECONDS:-10}; require_step=0; fi
pool_size=${V2_PG_POOL_SIZE:-40}
case "$pool_size" in 20|40) ;; *) echo 'V2_PG_POOL_SIZE должен быть равен 20 или 40' >&2; exit 2 ;; esac
root=$(git -C "$(dirname "${BASH_SOURCE[0]}")" rev-parse --show-toplevel)
mkdir -- "$destination"
out=$(realpath -- "$destination")
project="soldout-v2-${mode}-$(date +%s)-$$"
event=10000000-0000-4000-8000-000000000004

export COMPOSE_PROJECT_NAME=$project SEED_SEATS_PER_EVENT=4000 PSP_DELAY_MS=300 PSP_FAIL_RATE=0
export DB_MAX_CONNS=40 HANDLER_TIMEOUT=3s EVENTBUS_BUFFER=40000 QUEUE_ENABLED=false
export STORM_DURATION=2m EVENT_ID=10000000-0000-4000-8000-000000000001
export VERSION=$(git -C "$root" rev-parse --short HEAD)
export GOBIN=${GOBIN:-/tmp}

sed "s/^default_pool_size = .*/default_pool_size = $pool_size/" \
  "$root/soldout/compose/pgbouncer/pgbouncer.ini" > "$out/pgbouncer.ini"

cat > "$out/isolated.yml" <<EOF
services:
  postgres:
    ports: !reset []
  valkey:
    ports: !reset []
  pgbouncer:
    ports: !reset []
    volumes:
      - '$out/pgbouncer.ini:/etc/pgbouncer/pgbouncer.ini:ro'
  mailgw:
    ports: !reset []
  notifier:
    ports: !reset []
  otel-collector:
    ports: !reset []
  soldout:
    ports: !override ['127.0.0.1::8080']
  tempo:
    ports: !override ['127.0.0.1::3200']
  k6:
    user: '$(id -u):$(id -g)'
    volumes:
      - '$out:/results'
EOF

cd "$root/soldout"
overlays=(-f compose/lesson-02.yml -f compose/lesson-04.yml -f compose/lite.yml -f "$out/isolated.yml")
compose=(docker compose -f docker-compose.yml "${overlays[@]}")
make_overlays="-f compose/lesson-02.yml -f compose/lesson-04.yml -f compose/lite.yml -f '$out/isolated.yml'"
cleanup() {
  local status=$?
  if (( status != 0 )); then
    "${compose[@]}" logs --no-color --tail=250 soldout postgres pgbouncer notifier > "$out/failure.log" 2>&1 || true
  fi
  "${compose[@]}" down > "$out/down.log" 2>&1 || true
}
trap cleanup EXIT

{
  printf 'mode=%s\nproject=%s\nrevision=%s\n' "$mode" "$project" "$(git rev-parse HEAD)"
  printf 'started_utc=%s\n' "$(date -u +%FT%TZ)"
  printf 'seed_seats_per_event=%s\npsp_delay_ms=%s\npsp_fail_rate=%s\neventbus_buffer=%s\n' \
    "$SEED_SEATS_PER_EVENT" "$PSP_DELAY_MS" "$PSP_FAIL_RATE" "$EVENTBUS_BUFFER"
  printf 'pgbouncer_default_pool_size=%s\npgbouncer_query_wait_timeout_s=5\n' "$pool_size"
  printf 'v2_rate=%s\nv2_seconds=%s\nv2_require_step=%s\nstorm_duration=%s\nstorm_vus=1000\n' "$rate" "$seconds" "$require_step" "$STORM_DURATION"
  printf 'command='; printf '%q ' "$0" "$mode" "$destination"; printf '\n'
  sha256sum k6/v2.js tools/demo/v2-bench.sh tools/demo/v2-event.sql
  docker compose version
  docker info --format 'docker_cpus={{.NCPU}} docker_mem_bytes={{.MemTotal}} arch={{.Architecture}}'
  uname -sr
} > "$out/run.txt"

"${compose[@]}" up -d --wait --build > "$out/up.log" 2>&1
api="http://$("${compose[@]}" port soldout 8080)"
tempo="http://$("${compose[@]}" port tempo 3200)"
curl -fsS "$api/readyz" > "$out/ready.json"
docker inspect --format '{{.Name}} image={{.Image}} cpus={{.HostConfig.NanoCpus}} memory={{.HostConfig.Memory}}' $("${compose[@]}" ps -q) > "$out/limits.txt"

psql() { "${compose[@]}" exec -T postgres psql -v ON_ERROR_STOP=1 -U soldout -d soldout "$@"; }
if [[ "$mode" == storm ]]; then
  status=0
  make storm "COMPOSE_OVERLAYS=$make_overlays" K6_OUT= STEP=control 2>&1 | tee "$out/k6.log" || status=$?
  curl -fsS "$api/metrics" | grep -E '^http_requests_total\{|^eventbus_queue_depth ' > "$out/http-metrics.prom"
  "${compose[@]}" logs --no-color --no-log-prefix soldout 2>&1 |
    awk '/level=(ERROR|WARN)|status=5[0-9][0-9]/' > "$out/server-errors.log"
  "${compose[@]}" logs --no-color --no-log-prefix pgbouncer postgres 2>&1 |
    awk 'tolower($0) ~ /timeout|error|closing|failed/ && !/duplicate key/' > "$out/db-events.log"
  printf 'exit=%s\n' "$status" >> "$out/run.txt"
  exit "$status"
fi

psql < tools/demo/v2-event.sql > "$out/seed.log"
psql --csv -c 'SELECT event_id, sector_id, base_price_minor, paid_seats FROM sector_pricing ORDER BY sector_id' > "$out/seed.csv"
psql -Atc 'SELECT pg_stat_statements_reset()' > "$out/pg-reset.txt"

profile_pid=
if [[ "$mode" == baseline ]]; then
  (
    sleep 45
    date -u +%FT%TZ > "$out/profile-window.txt"
    curl -fsS --max-time 40 "$api/debug/pprof/profile?seconds=30" -o "$out/cpu.pprof"
    date -u +%FT%TZ >> "$out/profile-window.txt"
  ) &
  profile_pid=$!
fi

status=0
"${compose[@]}" --profile load run --rm --no-deps \
  -e "V2_EVENT_ID=$event" -e "V2_RATE=$rate" -e "V2_SECONDS=$seconds" -e "V2_REQUIRE_STEP=$require_step" \
  k6 run --log-format raw --console-output=/results/pay-traces.jsonl --summary-export=/results/k6-summary.json /scripts/v2.js \
  2>&1 | tee "$out/k6.log" || status=$?
if [[ -n "$profile_pid" ]]; then
  if (( status != 0 )) && [[ ! -s "$out/k6-summary.json" ]]; then kill "$profile_pid" 2>/dev/null || true; fi
  if ! wait "$profile_pid"; then status=1; fi
  if [[ -s "$out/cpu.pprof" ]]; then
    if command -v go >/dev/null; then
      go tool pprof -top -nodecount=30 "$out/cpu.pprof" > "$out/cpu-top.txt"
    else
      docker run --rm --network none -v "$out:/results:ro" golang:1.27-alpine go tool pprof -top -nodecount=30 /results/cpu.pprof > "$out/cpu-top.txt"
    fi
  fi
fi

psql --csv -c "SELECT calls, round(total_exec_time::numeric,3) AS total_exec_ms,
 round(mean_exec_time::numeric,3) AS mean_exec_ms, rows, regexp_replace(query, '[[:space:]]+', ' ', 'g') AS query
 FROM pg_stat_statements WHERE dbid = (SELECT oid FROM pg_database WHERE datname = current_database())
 AND query NOT LIKE '%pg_stat_statements%' ORDER BY total_exec_time DESC LIMIT 5" > "$out/pg-top5.csv"
psql --csv -c "SELECT p.sector_id, p.paid_seats, count(*) FILTER (WHERE o.status = 'paid') AS paid_items,
 min(h.price_minor) FILTER (WHERE o.status = 'paid') AS min_paid_price_minor,
 max(h.price_minor) FILTER (WHERE o.status = 'paid') AS max_paid_price_minor FROM sector_pricing p
 LEFT JOIN holds h ON h.event_id = p.event_id AND h.sector_id = p.sector_id
 LEFT JOIN order_items oi ON oi.hold_id = h.id LEFT JOIN orders o ON o.id = oi.order_id
 GROUP BY p.event_id, p.sector_id, p.paid_seats ORDER BY p.sector_id" > "$out/sector-sales.csv"

if [[ "$mode" == baseline && -s "$out/pay-traces.jsonl" ]]; then
  trace=$(python3 - "$out" <<'PY'
import json, pathlib, sys
directory = pathlib.Path(sys.argv[1])
records = []
for line in (directory / 'pay-traces.jsonl').read_text().splitlines():
    try:
        value = json.loads(line)
    except ValueError:
        continue
    if 'trace_id' in value and value['status'] == 200:
        records.append(value)
if records:
    slowest = max(records, key=lambda value: value['ms'])
    (directory / 'slowest-pay.json').write_text(json.dumps(slowest, indent=2) + '\n')
    print(slowest['trace_id'])
PY
)
  found=0
  if [[ -n "$trace" ]]; then
    for attempt in {1..15}; do
      if curl -fsS "$tempo/api/v2/traces/$trace" -o "$out/slowest-pay-trace.json" 2>> "$out/trace-fetch.log"; then found=1; break; fi
      sleep 2
    done
  fi
  if (( found == 0 )); then status=1; fi
fi

drained=0
for attempt in {1..30}; do
  depth=$(curl -fsS "$api/metrics" | awk '$1 == "eventbus_queue_depth" { print $2 }')
  pending=$(psql -Atc 'SELECT count(*) FROM outbox')
  printf 'eventbus_queue_depth=%s outbox_rows=%s\n' "$depth" "$pending" >> "$out/drain.txt"
  if [[ "$depth" == 0 && "$pending" == 0 ]]; then drained=1; break; fi
  sleep 2
done
if (( drained == 0 )); then status=1; fi
make invariants "COMPOSE_OVERLAYS=$make_overlays" 2>&1 | tee "$out/invariants.txt" || status=$?
printf 'exit=%s\n' "$status" >> "$out/run.txt"
exit "$status"
