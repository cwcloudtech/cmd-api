#!/usr/bin/env bash

# docker compose loads every service's env_file, even for a single service:
# the CI checkout has no .env, so start from the template.
[[ -f .env ]] || cp .env.dist .env

docker compose -f docker-compose-local.yml --profile tests build cmd-api-tests && \
docker compose -f docker-compose-local.yml --profile tests run --rm cmd-api-tests
