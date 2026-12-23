#!/bin/sh
# Runs the acceptance tests against a real OpenSandbox, Ward and PostgreSQL.
# It needs Docker, uv, Go and a few minutes, and up to 1 GiB of memory:
#
#	sh integration/run.sh
#	ATOLL_TEST_LONG=10m sh integration/run.sh -timeout 20m -run TestLongCommand
set -eu
cd "$(dirname "$0")"
# The workspace's module, or its release outside it.
server=$(go list -m -f '{{.Dir}}' github.com/luminyra/isle/opensandbox 2>/dev/null) ||
    server=$(go mod download -json github.com/luminyra/isle/opensandbox@latest | sed -n 's/^.*"Dir": "\(.*\)".*$/\1/p')
export ISLE_PIDS_LIMIT=256 ATOLL_TEST_DIR=integration
exec sh "$server/local.sh" sh ../integration.sh "$@"
