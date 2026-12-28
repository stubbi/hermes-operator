# Multi-platform gateways

Telegram, Discord, Slack, WhatsApp, and Signal all enabled on one
`HermesInstance`. Each gateway carries its own Secret so tokens can be
rotated independently.

## Apply

```bash
kubectl create namespace agents

# Replace the placeholder tokens before applying.
$EDITOR secrets.yaml
kubectl apply -n agents -f secrets.yaml
kubectl apply -n agents -f hermesinstance.yaml
```

## Verify gateway wiring

```bash
kubectl get sts multi-platform -n agents -o json \
  | jq -r '.spec.template.spec.containers[0].env[].name' \
  | grep -E 'TELEGRAM|DISCORD|SLACK|SIGNAL'
```

If a token Secret is missing, `kubectl apply` prints a warning and the pod
waits in `CreateContainerConfigError` until the Secret exists.

## Rotating a token

Update the Secret in place, then restart the pod: environment variables are
read when the container starts.

```bash
kubectl create secret generic hermes-slack \
  -n agents \
  --from-literal=botToken=NEW_TOKEN \
  --from-literal=appToken=APP_TOKEN \
  --dry-run=client -o yaml | kubectl apply -f -
kubectl delete pod multi-platform-0 -n agents
```
