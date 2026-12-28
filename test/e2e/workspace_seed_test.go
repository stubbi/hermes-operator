package e2e

import (
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Workspace seed", func() {
	It("puts seeded files on the volume and keeps what the agent changed", func() {
		const name = "e2e-workspace"
		// This image is not an agent and does not stay up, so a sidecar with the
		// user of the agent looks at the volume and writes to it.
		manifest := `
apiVersion: hermes.agent/v1
kind: HermesInstance
metadata: {name: e2e-workspace, namespace: default}
spec:
  image: {repository: ghcr.io/nginx/nginx-unprivileged, tag: "1.27"}
  storage: {persistence: {enabled: true, size: 1Gi}}
  sidecars:
    - name: shell
      image: busybox:1.37
      command: [sleep, "3600"]
      securityContext: {runAsUser: 1000, runAsGroup: 1000}
      volumeMounts: [{name: data, mountPath: /opt/data}]
  workspace:
    initialDirs: [projects/demo]
    initialFiles:
      - {path: SOUL.md, content: seeded}
      - {path: notes/finance/2026.md, content: seeded}
`
		sh := func(script string) func() string {
			return func() string {
				out, _ := kubectl("exec", name+"-0", "-n", "default", "-c", "shell", "--", "sh", "-c", "cd /opt/data && "+script)
				return strings.TrimSpace(out)
			}
		}
		DeferCleanup(func() {
			_, _ = kubectl("delete", "hermesinstance", name, "-n", "default", "--ignore-not-found", "--wait=false")
		})

		By("a new volume")
		out, err := runStdin("kubectl", []string{"apply", "-f", "-"}, manifest)
		Expect(err).NotTo(HaveOccurred(), out)
		Eventually(sh("cat SOUL.md && echo && cat notes/finance/2026.md && ls -d projects/demo")).
			Should(HaveSuffix("seeded\nseededprojects/demo"))

		By("the same volume after an edit and with one more path")
		Expect(sh("echo edited > SOUL.md && cat SOUL.md")()).To(HaveSuffix("edited"))
		out, err = runStdin("kubectl", []string{"apply", "-f", "-"}, manifest+"      - {path: notes/later.md, content: later}\n")
		Expect(err).NotTo(HaveOccurred(), out)
		Eventually(func() string {
			out, _ := kubectl("get", "configmap", name+"-workspace", "-n", "default", "-o", "jsonpath={.data}")
			return out
		}).Should(ContainSubstring("notes__later.md"))
		out, err = kubectl("delete", "pod", name+"-0", "-n", "default", "--grace-period=1")
		Expect(err).NotTo(HaveOccurred(), out)
		Eventually(sh("cat SOUL.md && cat notes/later.md")).Should(HaveSuffix("edited\nlater"))
	})
})
