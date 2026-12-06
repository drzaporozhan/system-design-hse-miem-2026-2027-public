#!/usr/bin/env bash
# Снимает статистику и план с остановленного изолированного прогона V2.
set -euo pipefail
run=${1:?укажите каталог завершённого прогона}
stats=${2:?укажите файл статистики}
plan=${3:?укажите SQL для EXPLAIN}
project=$(sed -n 's/^project=//p' "$run/run.txt")
[[ "$project" =~ ^soldout-v2-baseline-[0-9]+-[0-9]+$ ]]
volume=${project}_pgdata
docker volume inspect "$volume" >/dev/null
[[ -z $(docker ps --quiet --filter "volume=$volume") ]]

container=$(docker run --rm -d --network none --cpus=1 --memory=512m \
  -v "$volume:/var/lib/postgresql/data" soldout-postgres:17-hypopg \
  postgres -c shared_preload_libraries=pg_stat_statements)
trap 'docker stop "$container" >/dev/null' EXIT
for attempt in {1..20}; do
  if docker exec "$container" pg_isready -U soldout -d soldout >/dev/null 2>&1; then break; fi
  sleep 1
done
docker exec "$container" psql -X -U soldout -d soldout --csv -c \
  'SELECT calls,total_exec_time,query FROM pg_stat_statements ORDER BY total_exec_time DESC' > "$stats"
docker exec -i "$container" psql -X -U soldout -d soldout < "$plan"
