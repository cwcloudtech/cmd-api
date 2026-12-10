#!/usr/bin/env bash

BASE_DIR="$(dirname $0)"
REPO_PATH="${BASE_DIR}/.."
ARCH="${1}"
IMAGE="${2}"

[[ $ARCH ]] || ARCH="x86"

tag_and_push() {
  docker tag "comworkio/${2}:latest" "comworkio/${2}:${1}"
  docker push "comworkio/${2}:${1}"
}

cd "${REPO_PATH}" && git pull origin main || :
VERSION="$(cat VERSION)"
git config --global user.email "${GIT_EMAIL}"
git config --global user.name "${GIT_EMAIL}"
sha="$(git rev-parse --short HEAD)"
echo '{"version":"'"${VERSION}"'", "sha":"'"${sha}"'", "arch":"'"${ARCH}"'"}' > manifest.json

docker_compose_file="docker-compose.yml"
[[ -f docker-compose-build-${ARCH}.yml ]] && docker_compose_file="docker-compose-build-${ARCH}.yml"

echo "${DOCKER_ACCESS_TOKEN}" | docker login --username "${DOCKER_USERNAME}" --password-stdin

COMPOSE_DOCKER_CLI_BUILD=1 DOCKER_BUILDKIT=1 docker compose -f "${docker_compose_file}" build --build-arg TARGETARCH=amd64 "${IMAGE}"

[[ $ARCH == "x86" ]] && tag_and_push "latest" "${IMAGE}"
[[ $ARCH == "x86" ]] && tag_and_push "${VERSION}" "${IMAGE}"
[[ $ARCH == "x86" ]] && tag_and_push "${CI_COMMIT_BRANCH}-${CI_COMMIT_SHORT_SHA}" "${IMAGE}"
tag_and_push "latest-${ARCH}" "${IMAGE}"
tag_and_push "${VERSION}-${ARCH}" "${IMAGE}"
tag_and_push "${VERSION}-${ARCH}-${CI_COMMIT_SHORT_SHA}" "${IMAGE}"

git checkout manifest.json || :

exit 0
