#!/bin/sh
# Runs the real OpenFMR engine against this server. It needs OPENFMR_TERMINOLOGY_TEST_URL, the address
# of an empty PostgreSQL server for tests.
# With OPENFMR_ENGINE_DIR it uses the engine's code in that folder. If not, it downloads the published main.
set -eu
cd "$(dirname "$0")/.."
: "${OPENFMR_TERMINOLOGY_TEST_URL:?is not set}"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
trap 'exit 1' INT TERM
code=${OPENFMR_ENGINE_DIR:-}
if [ -z "$code" ]; then
	code=$work/code
	git clone -q --depth 1 https://github.com/openfmr/openfmr.git "$code"
fi
(cd "$code" && go build -o "$work/openfmr" ./cmd/openfmr)
OPENFMR_ENGINE="$work/openfmr" go test -count=1 -timeout 3m "$@" ./internal/enginetest
