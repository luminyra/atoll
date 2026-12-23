#!/bin/sh
# Runs the acceptance tests against a real OpenSandbox, Ward and PostgreSQL.
# It needs Docker, uv, Go and a few minutes, and up to 1 GiB of memory:
#
#	sh integration/run.sh
#	ATOLL_TEST_LONG=10m sh integration/run.sh -timeout 20m -run TestLongCommand
set -eu
cd "$(dirname "$0")"
# local.sh of the version that atoll requires, or of the workspace: it starts
# the OpenSandbox server that this version is for.
isle() { (cd .. && go list -m -f '{{.Dir}}' github.com/luminyra/isle/opensandbox); }
server=$(isle)
if [ -z "$server" ]; then
    (cd .. && go mod download github.com/luminyra/isle/opensandbox)
    server=$(isle)
fi
export ISLE_PIDS_LIMIT=256 ATOLL_TEST_DIR=integration
exec sh "$server/local.sh" sh ../integration.sh "$@"
