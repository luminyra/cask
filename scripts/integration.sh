#!/bin/sh
# Run the database contracts against disposable local servers.
set -eu
pg=
my=
cleanup() {
    if [ -n "$pg" ]; then docker rm -fv "$pg" >/dev/null; fi
    if [ -n "$my" ]; then docker rm -fv "$my" >/dev/null; fi
}
trap cleanup EXIT
pg_image=postgres:18.7@sha256:64c8b0d31e4ab6ea665e8426ea406a94bf52de3c05b3a4a8bf713704eefa9328
pg=$(docker run -d --rm -e POSTGRES_PASSWORD=test -e POSTGRES_DB=cask -p 127.0.0.1::5432 "$pg_image")
my=$(docker run -d --rm -e MYSQL_ROOT_PASSWORD=test -e MYSQL_ROOT_HOST=% -e MYSQL_DATABASE=cask -p 127.0.0.1::3306 mysql:8.4.13@sha256:2eefa37102820b382a2655dd5f0d3c237dc9e7101881cf8606f0552b134676ac)
pg_host=$(docker port "$pg" 5432/tcp)
# A test restarts the server, after which Docker would give it another port.
docker rm -fv "$pg" >/dev/null
pg=$(docker run -d -e POSTGRES_PASSWORD=test -e POSTGRES_DB=cask -p "$pg_host:5432" "$pg_image")
my_host=$(docker port "$my" 3306/tcp)
attempts=90
until docker exec "$pg" pg_isready -h 127.0.0.1 -U postgres -d cask >/dev/null 2>&1 &&
    docker exec "$my" mysql -h 127.0.0.1 -uroot -ptest cask -e 'SELECT 1' >/dev/null 2>&1; do
    attempts=$((attempts-1))
    if [ "$attempts" -eq 0 ]; then docker logs "$pg"; docker logs "$my"; exit 1; fi
    sleep 1
done
export POSTGRES_DSN="postgres://postgres:test@$pg_host/cask?sslmode=disable"
export POSTGRES_CONTAINER="$pg"
export MYSQL_DSN="root:test@tcp($my_host)/cask?parseTime=true&loc=UTC"
cd "$(dirname "$0")/.."
"${GO:-go}" test -race -count=1 -tags=integration -run '^TestIntegration' -v ./...
(cd casktest && "${GO:-go}" test -race -count=1 -v ./...)
(cd postgres && "${GO:-go}" test -race -count=1 -tags=integration -run '^TestIntegration' -v ./...)
(cd mysql && "${GO:-go}" test -race -count=1 -tags=integration -run '^TestIntegration' -v ./...)
if [ "${GOWORK:-off}" != off ]; then
    "${GO:-go}" test -race -count=1 -tags=integration -run '^TestIntegration' -v testdata/outbox_test.go
fi
