package e2e

import (
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// A real Honcho with a real Postgres. It needs no model: only the calls that
// store something are made, from the pod of the instance.
var _ = Describe("Honcho profile store", func() {
	It("becomes ready with an external Postgres and stores what the agent sends", func() {
		manifest := `
apiVersion: v1
kind: Secret
metadata: {name: e2e-honcho, namespace: default}
stringData:
  apiKey: e2e
  DB_CONNECTION_URI: postgresql+psycopg://honcho:e2e@e2e-honcho-db:5432/honcho
  LLM_OPENAI_API_KEY: e2e
---
apiVersion: v1
kind: Service
metadata: {name: e2e-honcho-db, namespace: default}
spec:
  selector: {app: e2e-honcho-db}
  ports: [{port: 5432}]
---
apiVersion: v1
kind: Pod
metadata: {name: e2e-honcho-db, namespace: default, labels: {app: e2e-honcho-db}}
spec:
  terminationGracePeriodSeconds: 1
  containers:
    - name: postgres
      image: docker.io/pgvector/pgvector:pg17
      env: [{name: POSTGRES_USER, value: honcho}, {name: POSTGRES_PASSWORD, value: e2e}]
---
apiVersion: hermes.agent/v1
kind: HermesInstance
metadata: {name: e2e-honcho, namespace: default}
spec:
  image: {repository: ghcr.io/nginx/nginx-unprivileged, tag: "1.27"}
  storage: {persistence: {enabled: true, size: 1Gi}}
  sidecars:
    - name: client
      image: docker.io/library/busybox:1.37
      command: [sleep, "3600"]
  profileStore:
    honcho:
      enabled: true
      persistence: {enabled: false}
      apiKeySecretRef: {name: e2e-honcho, key: apiKey}
      envFrom: [{secretRef: {name: e2e-honcho}}]
      additionalEgress:
        - to: [{podSelector: {matchLabels: {app: e2e-honcho-db}}}]
          ports: [{protocol: TCP, port: 5432}]
`
		DeferCleanup(func() {
			_, _ = runStdin("kubectl", []string{"delete", "-f", "-", "--ignore-not-found", "--wait=false"}, manifest)
		})
		out, err := runStdin("kubectl", []string{"apply", "-f", "-"}, manifest)
		Expect(err).NotTo(HaveOccurred(), out)

		Eventually(func() string {
			out, _ := kubectl("get", "hermesinstance", "e2e-honcho", "-n", "default",
				"-o", `jsonpath={.status.conditions[?(@.type=="ProfileStoreReady")].status}`)
			return out
		}, 5*time.Minute).Should(Equal("True"), func() string {
			out, _ := kubectl("logs", "deploy/e2e-honcho-honcho", "-n", "default", "--all-containers", "--tail=20")
			return out
		})

		out, err = kubectl("exec", "e2e-honcho-0", "-n", "default", "-c", "client", "--",
			"wget", "-q", "-O-", "-T", "10", "--header", "Content-Type: application/json",
			"--post-data", `{"id":"from-the-agent-pod"}`, "http://e2e-honcho-honcho:8000/v3/workspaces")
		Expect(err).NotTo(HaveOccurred(), out)
		out, err = kubectl("exec", "e2e-honcho-db", "-n", "default", "--",
			"psql", "-U", "honcho", "-tAc", "select name from workspaces")
		Expect(err).NotTo(HaveOccurred(), out)
		Expect(strings.TrimSpace(out)).To(Equal("from-the-agent-pod"))
	})
})
