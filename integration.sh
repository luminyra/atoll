#!/bin/sh
set -eu
cd "$(dirname "$0")"
password=$(openssl rand -hex 24)
container=$(docker run -d --rm -e POSTGRES_PASSWORD="$password" -p 127.0.0.1::5432 postgres:18-alpine)
trap 'docker rm -f "$container" >/dev/null' EXIT
for n in $(seq 1 60); do
    if docker exec "$container" pg_isready -h 127.0.0.1 -U postgres >/dev/null; then break; fi
    sleep 1
done
address=$(docker port "$container" 5432/tcp)
export ATOLL_TEST_DATABASE_URL="postgres://postgres:$password@$address/postgres?sslmode=disable"
# The tests serve ward/authz from ward's schema: the workspace's ward, or a
# release outside it.
ward=$(go list -m -f '{{.Dir}}' github.com/luminyra/ward 2>/dev/null) ||
    ward=$(go mod download -json github.com/luminyra/ward@v0.23.1 | sed -n 's/^.*"Dir": "\(.*\)".*$/\1/p')
export WARD_MIGRATIONS="$ward/internal/adapter/persistence/migrations"
go test -race -count=1 -tags integration "$@" ./...
