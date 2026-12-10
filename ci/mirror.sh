#!/bin/bash

REPO_PATH="${PROJECT_HOME}/cmd-api/"

cd "${REPO_PATH}" && git pull origin main || :
git push github main
# TODO: remove once the master branch is gone on GitHub (renamed main)
git push github --delete master || :
exit 0
