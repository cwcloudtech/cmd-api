#!/usr/bin/env bash

REPO_PATH="${PROJECT_HOME}/cmd-api"

cd "${REPO_PATH}"
git pull origin main || :
git push github main -f || :
git push pgitlab main -f || :
exit 0
