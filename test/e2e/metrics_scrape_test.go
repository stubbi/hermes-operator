package e2e

import (
	"fmt"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const scrapeImage = "docker.io/library/busybox:1.37"

// What Prometheus would get from an instance, asked with wget from a listed and
// from another namespace. Prometheus itself is not installed here.
var _ = Describe("Scraping a metrics sidecar", Ordered, func() {
	const listed, unlisted = "e2e-scrape-listed", "e2e-scrape-unlisted"
	const (
		answers = "e2e_metric 1"
		refused = "Connection refused"
		blocked = "timed out"
	)

	instance := func(name, sidecarCommand string, serviceMonitor bool) string {
		sidecars := ""
		if sidecarCommand != "" {
			sidecars = fmt.Sprintf(`
  sidecars:
    - name: exporter
      image: %s
      command: ["sh", "-c", %q]
      ports: [{name: metrics, containerPort: 9100}]`, scrapeImage, sidecarCommand)
		}
		return fmt.Sprintf(`---
apiVersion: hermes.agent/v1
kind: HermesInstance
metadata: {name: %s, namespace: default}
spec:
  image: {repository: ghcr.io/nginx/nginx-unprivileged, tag: "1.27"}
  storage: {persistence: {enabled: true, size: 1Gi}}
  security: {networkPolicy: {allowedIngressNamespaces: [%s]}}
  observability: {serviceMonitor: {enabled: %t}}%s
`, name, listed, serviceMonitor, sidecars)
	}
	scraper := func(namespace string) string {
		return fmt.Sprintf(`---
apiVersion: v1
kind: Namespace
metadata: {name: %s}
---
apiVersion: v1
kind: Pod
metadata: {name: scraper, namespace: %s}
spec:
  terminationGracePeriodSeconds: 0
  containers: [{name: wget, image: %s, command: [sleep, "3600"]}]
`, namespace, namespace, scrapeImage)
	}

	// The container port differs from the Service port (9090) on purpose.
	scrape := func(namespace, name string) func() string {
		return func() string {
			ip, err := kubectl("get", "pod", name+"-0", "-n", "default", "-o", "jsonpath={.status.podIP}")
			if err != nil || ip == "" {
				return "no pod IP: " + ip
			}
			out, _ := kubectl("exec", "-n", namespace, "scraper", "--",
				"wget", "-T", "3", "-qO-", "http://"+strings.TrimSpace(ip)+":9100/metrics")
			return out
		}
	}
	servicePorts := func(name string) func() string {
		return func() string {
			out, _ := kubectl("get", "endpointslice", "-n", "default", "-l", "kubernetes.io/service-name="+name,
				"-o", `jsonpath={range .items[*].ports[*]}{.name}:{.port} {end}`)
			return strings.TrimSpace(out)
		}
	}

	BeforeAll(func() {
		const exporter = "mkdir -p /tmp/www && echo 'e2e_metric 1' > /tmp/www/metrics && exec httpd -f -p 9100 -h /tmp/www"
		manifest := scraper(listed) + scraper(unlisted) +
			instance("e2e-scrape-none", "", true) +
			instance("e2e-scrape-down", "exec sleep 3600", true) +
			instance("e2e-scrape-up", exporter, true) +
			instance("e2e-scrape-off", exporter, false)
		DeferCleanup(func() {
			_, _ = runStdin("kubectl", []string{"delete", "--ignore-not-found", "--wait=false", "-f", "-"}, manifest)
		})
		out, err := runStdin("kubectl", []string{"apply", "-f", "-"}, manifest)
		Expect(err).NotTo(HaveOccurred(), out)
		for _, namespace := range []string{listed, unlisted} {
			out, err = kubectl("wait", "pod/scraper", "-n", namespace, "--for=condition=Ready", "--timeout=2m")
			Expect(err).NotTo(HaveOccurred(), out)
		}
	})

	It("has no target without a container port named metrics", func() {
		Eventually(servicePorts("e2e-scrape-none")).Should(Equal("gateway:8443"))
	})

	It("has a target that is down when nothing listens on the port", func() {
		Eventually(servicePorts("e2e-scrape-down")).Should(ContainSubstring("metrics:9100"))
		Eventually(scrape(listed, "e2e-scrape-down")).Should(ContainSubstring(refused))
	})

	It("reaches an exporter only from a listed namespace", func() {
		Eventually(servicePorts("e2e-scrape-up")).Should(ContainSubstring("metrics:9100"))
		Eventually(scrape(listed, "e2e-scrape-up")).Should(ContainSubstring(answers))
		Consistently(scrape(unlisted, "e2e-scrape-up"), 8*time.Second, time.Second).Should(ContainSubstring(blocked))
	})

	It("keeps the port closed when the ServiceMonitor is disabled", func() {
		Eventually(servicePorts("e2e-scrape-off")).Should(ContainSubstring("metrics:9100"))
		Eventually(scrape(listed, "e2e-scrape-off")).Should(ContainSubstring(blocked))
		Consistently(scrape(listed, "e2e-scrape-off"), 8*time.Second, time.Second).Should(ContainSubstring(blocked))
	})
})
