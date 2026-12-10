ARG GOLANG_VERSION=1.26-alpine
ARG ALPINE_VERSION=3.22

FROM golang:${GOLANG_VERSION} AS build

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY main.go VERSION ./
COPY internal ./internal

RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/cmd-api .

FROM build AS unit_tests

CMD ["go", "test", "-v", "./..."]

FROM alpine:${ALPINE_VERSION} AS api

# The CI only builds amd64 (x86) images; TARGETARCH is set by buildx and
# only allows a local build on another architecture.
ARG TARGETARCH=amd64
ARG K8S_VERSION=1.37.4
ARG YQ_VERSION=v4.54.3
ARG HELM_VERSION=v4.3.3

# listening on CMD_API_RUN_HOST:CMD_API_RUN_PORT (or the former
# FLASK_RUN_HOST:FLASK_RUN_PORT), 0.0.0.0:8080 by default
ENV LOG_LEVEL="INFO" \
    MANIFEST_FILE_PATH=/manifest.json

ADD https://get.helm.sh/helm-${HELM_VERSION}-linux-${TARGETARCH}.tar.gz /tmp/helm.tar.gz

# docker-cli: the client only, to use the host's daemon through a mounted
# /var/run/docker.sock (i.e. docker system prune)
RUN apk add --no-cache bash ca-certificates curl docker-cli jq tzdata && \
    curl -fsSLo /usr/bin/kubectl "https://dl.k8s.io/release/v${K8S_VERSION}/bin/linux/${TARGETARCH}/kubectl" && \
    chmod +x /usr/bin/kubectl && \
    curl -fsSLo /usr/bin/yq "https://github.com/mikefarah/yq/releases/download/${YQ_VERSION}/yq_linux_${TARGETARCH}" && \
    chmod +x /usr/bin/yq && \
    tar -xzf /tmp/helm.tar.gz -C /tmp && \
    mv "/tmp/linux-${TARGETARCH}/helm" /usr/bin/helm && \
    chmod +x /usr/bin/helm && \
    rm -rf /tmp/helm.tar.gz "/tmp/linux-${TARGETARCH}"

COPY --from=build /out/cmd-api /usr/bin/cmd-api
COPY manifest.json /

# the commands run from / like with the former Flask image
WORKDIR /

EXPOSE 8080

CMD ["/usr/bin/cmd-api"]
