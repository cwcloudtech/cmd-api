# cmd-api Helm chart

```shell
helm upgrade --install cmd-api ./helm -n cmd-api --create-namespace \
  --set api_cmd="kubectl get pods" \
  --set rbac.create=true \
  --set 'rbac.rules[0].apiGroups[0]=' \
  --set 'rbac.rules[0].resources[0]=pods' \
  --set 'rbac.rules[0].verbs={get,list}'
```

See [`values.yaml`](./values.yaml) for every option (argv + regexp, scripts mounted from a configmap, Discord, Slack, OpenTelemetry, ingress, RBAC).

## Test the chart with kind

```shell
kind create cluster
helm upgrade --install cmd-api ./helm -n cmd-api --create-namespace
kubectl -n cmd-api port-forward svc/cmd-api 8080:8080
curl localhost:8080/cmd
```
