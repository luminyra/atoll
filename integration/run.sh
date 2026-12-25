#!/bin/sh
# Runs the acceptance tests against a real Docker, Ward and PostgreSQL. It
# needs Docker 28, Go and a few minutes, and up to 1 GiB of memory:
#
#	sh integration/run.sh
#	ATOLL_TEST_LONG=10m sh integration/run.sh -timeout 20m -run TestLongCommand
#
# ISLE_DOCKER is Docker's socket, that of the current context by default. No
# other atoll may use it.
set -eu
cd "$(dirname "$0")"
if [ -z "${ISLE_DOCKER:-}" ]; then
    ISLE_DOCKER=$(docker context inspect --format '{{.Endpoints.docker.Host}}' | sed 's#^unix://##')
fi
if [ -n "$(docker -H "unix://$ISLE_DOCKER" ps -aq --filter label=isle-owner=atoll)" ]; then
    echo "atoll has sandboxes on this Docker already" >&2
    exit 1
fi
export ISLE_DOCKER ATOLL_TEST_DIR=integration
exec sh ../integration.sh "$@"
