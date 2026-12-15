#!/bin/sh
# Benchmark cask against handwritten database/sql on a disposable PostgreSQL server.
set -eu
pg=
cleanup() {
    if [ -n "$pg" ]; then docker rm -fv "$pg" >/dev/null; fi
}
trap cleanup EXIT
pg=$(docker run -d --rm -e POSTGRES_PASSWORD=test -e POSTGRES_DB=cask -p 127.0.0.1::5432 postgres:18.7@sha256:64c8b0d31e4ab6ea665e8426ea406a94bf52de3c05b3a4a8bf713704eefa9328)
pg_host=$(docker port "$pg" 5432/tcp)
attempts=90
until docker exec "$pg" pg_isready -h 127.0.0.1 -U postgres -d cask >/dev/null 2>&1; do
    attempts=$((attempts-1))
    if [ "$attempts" -eq 0 ]; then docker logs "$pg"; exit 1; fi
    sleep 1
done
export POSTGRES_DSN="postgres://postgres:test@$pg_host/cask?sslmode=disable"
cd "$(dirname "$0")/.."
"${GO:-go}" test -tags=benchpg -run '^$' -bench '^BenchmarkPostgres$' -benchmem -count="${COUNT:-8}" -benchtime="${BENCHTIME:-1s}" .
