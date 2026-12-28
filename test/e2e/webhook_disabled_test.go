package e2e

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Operator without its webhook", func() {
	It("keeps running and reconciles with webhook.enabled=false", func() {
		DeferCleanup(func() {
			_, _ = kubectl("delete", "hermesinstance", "e2e-no-webhook", "-n", "default", "--ignore-not-found", "--wait=false")
			installOperator()
			waitForWebhook()
		})
		installOperator("--set", "webhook.enabled=false")

		out, err := runStdin("kubectl", []string{"apply", "-f", "-"}, `
apiVersion: hermes.agent/v1
kind: HermesInstance
metadata: {name: e2e-no-webhook, namespace: default}
spec:
  image: {repository: ghcr.io/nginx/nginx-unprivileged, tag: "1.27"}
  storage: {persistence: {enabled: true, size: 1Gi}}
`)
		Expect(err).ToNot(HaveOccurred(), "kubectl apply failed: %s", out)
		Eventually(func() string {
			out, _ := kubectl("get", "statefulset", "e2e-no-webhook", "-n", "default", "-o", "jsonpath={.metadata.name}")
			return out
		}).Should(Equal("e2e-no-webhook"), "operator never created the StatefulSet")
		Eventually(func() string {
			out, _ := kubectl("get", "pods", "-n", "hermes-system", "-l", "app.kubernetes.io/name=hermes-operator",
				"-o", "jsonpath={.items[*].status.containerStatuses[0].restartCount}")
			return out
		}).Should(Equal("0"), "the operator restarted")
	})
})
