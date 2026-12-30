# CMD Api

<p align="center"><img src="assets/logo.png" alt="cmd-api" width="200" /></p>

Do you want to expose a piece of shell as a Restful API without having to worry about looking for a complex or non-existent FaaS solution on your cloud provider? This is for you!

This is the low cost FaaS that can be run wherever there is an OCI container runtime (designed for Kubernetes: kubectl and helm are shipped in the image, plus the docker CLI).

Since the `3.0.0` version, cmd-api is written in Go (it was previously a Python/Flask app). The environment variables, the endpoints and their payloads didn't change, so upgrading is transparent.

## Table of content

[[_TOC_]]

## Git repo

* Main repo: https://gitness.cwcloud.tech/oss/cmd-api
* Github mirror backup: https://github.com/cwcloudtech/cmd-api
* Gitlab mirror backup: https://gitlab.com/cwcloudtech/cmd-api

## Image on the dockerhub

The image is available and versioned here: https://hub.docker.com/r/comworkio/cmd-api

Only x86/amd64 images are built, tagged `latest`, `<version>` (i.e. `3.0.0`, see the [`VERSION`](./VERSION) file), `latest-x86`, `<version>-x86` and `<version>-x86-<commit sha>`:

```shell
docker pull comworkio/cmd-api:latest
docker pull comworkio/cmd-api:3.0.0
docker pull comworkio/cmd-api:3.0.0-x86
```

## How to use

You'll only have to configure this image as a pod if you're using Kubernetes or container if you're using something like docker, docker compose, podman or whatever.

You'll find an example with docker compose [here](./docker-compose.yml) and a Helm chart for Kubernetes [there](./helm).

### Helm chart

```shell
helm upgrade --install cmd-api ./helm -n cmd-api --create-namespace --set api_cmd="kubectl get pods"
```

See the [values](./helm/values.yaml): argv and its regexp, scripts mounted from a configmap in `/scripts`, service account and RBAC rules for kubectl/helm, Discord, Slack, OpenTelemetry, ingress...

### What's available in there

This image will provide you the following executables:
* bash
* sed / awk (busybox)
* curl
* jq
* yq
* kubectl
* helm
* docker (the CLI only, since `3.2.2`)

N.B:
* To use the host's Docker daemon (i.e. a `docker system prune -af` cleaning cron), mount its socket: `-v /var/run/docker.sock:/var/run/docker.sock` (`cmd_api_docker_socket: true` in the comwork-infra-backbone ansible role). It gives root access to the host: set a `CMD_API_KEY`.
* Python isn't shipped anymore since the `3.0.0` version. If there is something that miss, feel free to write your own Dockerfile that inherit this image (`comworkio/cmd-api`), i.e. `RUN apk add --no-cache python3`.
* If you think that there is too much stuffs in this image, feel free to pick only what you need with a multistage build (the API is the single static binary `/usr/bin/cmd-api`)!

### Environment variables

* `API_CMD`: the command to run when you call the endpoints (that can be an invocation of a shell script mounted via configmap or whatever). It's run with `/bin/sh -c`.
* `ENABLE_ARGV`(optional): enable the endpoint POST that can take args (beware of malicious injections, if you need it, take a look to the variable below). Take `enabled` or `disabled` as value
* `REGEXP_ARGV`(optional): regexp to match the args syntax (in order to avoid malicious commands injections). When it's set, the args also can't contain any of `'`, `"`, `&`, `;`, `|`, `\`, `$`
* `CMD_API_RUN_HOST`(optional): api address (default binded to `0.0.0.0`, shouldn't change on a Kubernetes context)
* `CMD_API_RUN_PORT`(optional): api port (default binded to `8080`)
* `FLASK_RUN_HOST` / `FLASK_RUN_PORT`(optional): the names of the former Flask version, still supported. Every `FLASK_XXX` variable can also be set as `CMD_API_XXX`, which takes precedence
* `CMD_API_KEY`(optional): when it's set, the command endpoints (`/cmd`, `/cmd-api`, `/cmd/async`... with or without `/v1`) and the MCP server (`/v1/ai/mcp`) need this key in the `X-Api-Key` header (or `Authorization: Bearer <key>` for the MCP server), otherwise they answer `401`. The healthcheck, the manifest and the metrics stay open
* `API_CMD_NAME`(optional): the name of this instance (i.e. the tenant or what the command is for, when several cmd-api run on the same machine). When it's set, it's in every log line (`cmd_name`), the OpenTelemetry resource and the Discord and Slack notifications (`[INFO] :zap: <name>: ...`)
* `CMD_API_DESCRIPTION`(optional): what the command does, given to the AI agents by the MCP server
* `MANIFEST_FILE_PATH`(optional): a json manifest file path (a file that you can override to provide apps information like the version built etc, default `/manifest.json`)
* `LOG_LEVEL`(optional): `DEBUG`, `INFO` (default), `WARN` or `ERROR`
* `LOG_FORMAT`(optional): `json` (default) or `text`
* `DISCORD_TOKEN`(optional): a Discord webhook token (`{id}/{token}`) to get a notice for every command invocation (executed, failed or refused). Disabled when empty (default) or `changeit`
* `DISCORD_USERNAME`(optional): the Discord username of the notices (default `cmd-api`)
* `SLACK_TOKEN`(optional): the token of a Slack incoming webhook (`T.../B.../...`, the part after `https://hooks.slack.com/services/`) to get the same notices on Slack. Disabled when empty (default) or `changeit`. It's independent of Discord: with both, each notice goes to both
* `SLACK_USERNAME`(optional): the Slack username of the notices (default `cmd-api`)
* `OTEL_COLLECTOR_ENDPOINT`(optional): OpenTelemetry collector endpoint for the traces, logs and metrics (disabled by default)
* `OTEL_COLLECTOR_PROTO`(optional): `otlp/grpc` (default) or `otlp/http`
* `OTEL_COLLECTOR_TLS_CHECK`(optional): `true` to use TLS (default `false`)
* `OTEL_COLLECTOR_USERNAME` and `OTEL_COLLECTOR_PASSWORD`, or `OTEL_COLLECTOR_AUTH_HEADER`(optional): collector authentication

### The endpoints

Every endpoint also answers with the `/v1` prefix (i.e. `/v1/health` or `/health`, `/v1/cmd` or `/cmd`), with or without trailing slash.

* `/` (or `/v1/`): the Swagger UI (like storage-bridge), whatever the client; the healthcheck is `/health`
* `/health`: healthcheck endpoint
* `/cmd` or `/cmd-api`: synchronous execution of the command (you'll get the output in the http response body)
* `/cmd/async` or `/cmd-api/async`: asynchronous execution of the command (you won't get the output in the http response body, it goes to the logs)
* `/manifest`: get the manifest informations
* `/metrics`: Prometheus metrics (`cmd_api_commands_total`, `cmd_api_command_duration_seconds`, `cmd_api_async_commands_running`, HTTP requests, Go runtime)
* `/v1/ai/mcp`: the MCP server, see below
* `/openapi.json`: the OpenAPI specification (generated from the routes, with the request and response payloads)

Every response carries a `X-Cid` correlation id header (sent back if you provide one), which is also in the logs, the traces and the Discord and Slack notices. When the command fails (non zero exit code), the API answers a 500 with a generic reason and the cid, the output is in the logs.

See the test with docker part to get more details about those endpoints.

### MCP server

`POST /v1/ai/mcp` is a [MCP](https://modelcontextprotocol.io) server (streamable HTTP, without session) that gives an AI agent (Claude Desktop, an IDE, CWCloud...) the `cmd_api_run` tool to run the command (synchronously by default with its output, or in the background with `"async": true`, with an optional `argv` going through the same `ENABLE_ARGV` / `REGEXP_ARGV` checks), and the skills describing the command (`CMD_API_DESCRIPTION`, the exact command line, so the agent shows it to the user and asks "Do you want to continue?" before running it, and the accepted arguments; don't put secrets in `API_CMD`, reference environment variables instead) and the HTTP API, as the `cmd_api_skill` tool, as resources and as the `cmd_api_assistant` prompt.

```json
{
  "mcpServers": {
    "cmd-api": {
      "type": "http",
      "url": "https://cmd-api.example.com/v1/ai/mcp",
      "headers": { "X-Api-Key": "<CMD_API_KEY>" }
    }
  }
}
```

## Test with docker

```shell
$ docker compose up
$ curl localhost:8080
{"status":"ok","alive":true}
$ curl localhost:8080/cmd
{"status":"ok","executed":true,"details":"total 76\ndrwxr-xr-x    2 root     root          4096 Dec 10 20:43 bin\n..."}
$ curl -X POST localhost:8080/cmd -d '{"argv": "-a"}'
{"status":"ok","executed":true,"details":"total 76\ndrwxr-xr-x    2 root     root          4096 Dec 10 20:43 bin\n..."}
$ curl -X POST localhost:8080/cmd -d '{"argv": "-a; rm -rf /"}'
{"status":"forbidden","reason":"Args -a; rm -rf / are not matching ^\\-a$","cid":"0f5c..."}
$ curl localhost:8080/cmd/async
{"status":"ok","executed":true,"async":true}
$ curl -X POST localhost:8080/cmd/async -d '{"argv": "-a"}'
{"status":"ok","executed":true,"async":true}
$ curl localhost:8080/manifest
{"arch":"x86","sha":"1c7cb1f","version":"3.0.0"}
```

## Development

```shell
cp .env.dist .env # replace the environment values in this file
docker compose -f docker-compose-local.yml up --force-recreate --build
```

Run the unit tests:

```shell
go test ./...
# or with docker
./ci/test.sh
```
