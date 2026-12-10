#!/bin/bash

REPO_PATH="${PROJECT_HOME}/cmd-api/"

cd "${REPO_PATH}" && git pull origin main || :
git push github main
exit 0
