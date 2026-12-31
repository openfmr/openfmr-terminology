#!/bin/sh
# Runs every test on PostgreSQL 16 and 18 at the same time, using temporary containers.
# Usage: scripts/test.sh [extra "go test" options]
# With OPENFMR_TERMINOLOGY_TEST_URLS, a list of addresses, it uses those servers and no Docker.
set -eu
cd "$(dirname "$0")/.."

test -z "$(gofmt -l .)" || { gofmt -d .; exit 1; }
go vet ./...

names=
trap 'test -z "$names" || docker rm -fv $names >/dev/null 2>&1; rm -rf "$logs"' EXIT
trap 'exit 1' INT TERM
logs=$(mktemp -d)
urls=${OPENFMR_TERMINOLOGY_TEST_URLS:-}
if [ -z "$urls" ]; then
	for version in 16 18; do
		name="openfmr-terminology-test-$version-$$"
		names="$names $name"
		# Nothing here has to survive a power cut, so PostgreSQL need not wait for the disk.
		docker run -d --rm --name "$name" -e POSTGRES_PASSWORD=test -p 127.0.0.1::5432 "postgres:$version-alpine" -c fsync=off >/dev/null
	done
	for name in $names; do
		until docker exec "$name" pg_isready -q -U postgres -h 127.0.0.1; do sleep 1; done
		urls="$urls postgres://postgres:test@$(docker port "$name" 5432/tcp | head -n 1)/postgres"
	done
fi

# More tests at a time would need more connections than PostgreSQL allows.
pids= n=0
for url in $urls; do
	n=$((n + 1))
	OPENFMR_TERMINOLOGY_TEST_URL="$url" go test -count=1 -parallel 3 "$@" ./... >"$logs/$n" 2>&1 &
	pids="$pids $!"
done
failed=0 n=0
for pid in $pids; do
	n=$((n + 1))
	wait "$pid" || failed=1
	echo "== PostgreSQL server $n"
	cat "$logs/$n"
done
exit $failed
