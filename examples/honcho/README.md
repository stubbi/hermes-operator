# Honcho profile store

Hermes-agent uses [Honcho](https://github.com/plastic-labs/honcho) to keep
dialectic user profiles per chat partner. This example enables the optional
Honcho companion managed by the operator: the Honcho API and its worker, with a
Service and a NetworkPolicy, next to the `HermesInstance` it serves.

Honcho keeps everything in a Postgres database with the
[pgvector](https://github.com/pgvector/pgvector) extension. The operator does
not run that database. `postgres.yaml` starts a small one to try the example.

## Prerequisites

```bash
kubectl create namespace agents

PGPASSWORD=$(openssl rand -hex 16)
kubectl create secret generic hermes-honcho -n agents \
  --from-literal=apiKey=$(openssl rand -hex 32) \
  --from-literal=postgresPassword=$PGPASSWORD \
  --from-literal=databaseUri=postgresql+psycopg://honcho:$PGPASSWORD@honcho-postgres:5432/honcho \
  --from-literal=openaiApiKey=REPLACE_WITH_OPENAI_API_KEY
```

For your own database, set `databaseUri` to it and change the rule in
`additionalEgress` to its address. Percent-encode special characters in the
password. For other model providers see the
[Honcho configuration](https://github.com/plastic-labs/honcho/blob/v3.9.0/.env.template).

## Apply

```bash
kubectl apply -n agents -f postgres.yaml -f hermesinstance.yaml
```

The agent also needs a model of its own, which this example does not configure.

## Verify

```bash
kubectl get deploy,svc,networkpolicy honcho-honcho -n agents

kubectl get hi honcho -n agents -o jsonpath='{.status.conditions[?(@.type=="ProfileStoreReady")]}'
# { "type":"ProfileStoreReady", "status":"True", "reason":"Ready", ...}
```

If the pod stays in `Init`, it cannot reach the database:

```bash
kubectl logs -n agents deploy/honcho-honcho -c migrate
```

After a conversation, the messages and what Honcho has learned from them:

```bash
kubectl exec -n agents honcho-postgres-0 -- psql -U honcho -c \
  "select (select count(*) from messages) as messages, (select count(*) from documents) as learned"
```

If both stay at 0, check that the agent image has the Honcho client. The one
that is built from `images/hermes-agent` has it, the upstream image may not:

```bash
kubectl exec -n agents honcho-0 -c hermes -- /opt/hermes/.venv/bin/python -c "import honcho"
```

## Authentication

The agent sends `apiKey` to Honcho, and the NetworkPolicy lets only the agent
in. Honcho checks the key only when you turn that on: add `AUTH_USE_AUTH=true`
and `AUTH_JWT_SECRET` to `env`, and put a token signed with that secret into
`apiKey`.

## Persistence

Back up the Postgres database: it holds all of Honcho's data. With
`persistence.enabled: true` the operator also creates the PVC
`<name>-honcho-data`. It holds only the snapshots of a `HermesSelfConfig` with
`addProfileSnapshot`, survives upgrades and restarts, and is deleted together
with the `HermesInstance`.
