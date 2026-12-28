package conformance

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"

	hermesv1 "github.com/paperclipinc/hermes-operator/api/v1"
)

// make conformance-upgrade builds the previous release from its tag, puts its
// chart into upgradeFromChart and names the tag in CONFORMANCE_UPGRADE_FROM.
const (
	upgradeFromChart = "../../bin/upgrade-from/charts/hermes-operator"
	headChart        = "../../charts/hermes-operator"
)

var _ = Describe("upgrade-path matrix", func() {
	const name = "upgraded"

	It("keeps an instance of the previous release and its data", func() {
		from, head := os.Getenv("CONFORMANCE_UPGRADE_FROM"), os.Getenv("CONFORMANCE_IMG")
		if from == "" || head == "" {
			Skip("replaces the installed operator: run make conformance-upgrade")
		}
		ctx := context.Background()
		c := newClient()
		ns := freshNamespace("upgrade")
		DeferCleanup(deleteNamespace, ns)
		key := types.NamespacedName{Namespace: ns, Name: name}

		install := func(chart, image string) {
			GinkgoHelper()
			repository, tag, _ := strings.Cut(image, ":")
			out, err := run("helm", "upgrade", "--install", "hermes-operator", chart,
				"--namespace", operatorNamespace, "--create-namespace",
				"--set", "image.repository="+repository, "--set", "image.tag="+tag, "--set", "image.pullPolicy=IfNotPresent",
				"--wait", "--timeout=5m")
			Expect(err).ToNot(HaveOccurred(), out)
			out, err = kubectl("-n", operatorNamespace, "get", "deploy", "hermes-operator", "-o", "jsonpath={.spec.template.spec.containers[0].image}")
			Expect(err).ToNot(HaveOccurred(), out)
			Expect(out).To(Equal(image))
		}
		inPod := func(command string) string {
			GinkgoHelper()
			out, err := kubectl("-n", ns, "exec", name+"-0", "-c", "hermes", "--", "sh", "-c", command)
			Expect(err).ToNot(HaveOccurred(), out)
			return strings.TrimSpace(out)
		}
		manifest := func(value string) string {
			return fmt.Sprintf(`
apiVersion: hermes.agent/v1
kind: HermesInstance
metadata: {name: %s, namespace: %s}
spec:
  image: {repository: ghcr.io/stubbi/hermes-agent, tag: v0.16.0}
  storage: {persistence: {enabled: true, size: 1Gi}}
  selfConfigure: {enabled: true, protectedKeys: [image], allowedActions: [envVars]}
  env: [{name: FROM_USER, value: %q}]
`, name, ns, value)
		}
		// apply is server-side, so that a change here keeps the variable of the
		// self-config request. It retries: right after a rollout the webhooks may
		// not answer yet.
		apply := func(yaml string) {
			GinkgoHelper()
			Eventually(func() (string, error) {
				return runStdin("kubectl", []string{"apply", "--server-side", "-f", "-"}, yaml)
			}).WithTimeout(time.Minute).Should(ContainSubstring(name))
		}
		variables := func() map[string]string {
			sts := &appsv1.StatefulSet{}
			if err := c.Get(ctx, key, sts); err != nil {
				return nil
			}
			return envValues(sts.Spec.Template.Spec.Containers[0].Env, "FROM_USER", "FROM_AGENT")
		}

		By("running an instance with the operator of " + from)
		install(upgradeFromChart, "hermes-operator:"+from)
		apply(manifest("before"))
		apply(fmt.Sprintf(`
apiVersion: hermes.agent/v1
kind: HermesSelfConfig
metadata: {name: %[1]s-request, namespace: %[2]s}
spec: {instanceRef: %[1]s, addEnvVars: [{name: FROM_AGENT, value: "before"}]}
`, name, ns))
		Eventually(variables).Should(Equal(map[string]string{"FROM_USER": "before", "FROM_AGENT": "before"}))
		rolledOut(ns, name)
		waitForInstanceReady(ctx, c, ns, name, idempotencyReadyWait)
		inPod("echo kept > /opt/data/conformance-marker")
		claim := &corev1.PersistentVolumeClaim{}
		Expect(c.Get(ctx, types.NamespacedName{Namespace: ns, Name: name + "-data"}, claim)).To(Succeed())
		pod := &corev1.Pod{}
		podKey := types.NamespacedName{Namespace: ns, Name: name + "-0"}
		Expect(c.Get(ctx, podKey, pod)).To(Succeed())

		By("upgrading the operator to " + head)
		install(headChart, head)
		// The new operator reconciles every instance when it starts. Whether that
		// restarts the agent depends on the release, so it is only logged.
		oldPod := pod.UID
		time.Sleep(30 * time.Second)
		rolledOut(ns, name)
		Expect(c.Get(ctx, podKey, pod)).To(Succeed())
		fmt.Fprintf(GinkgoWriter, "the upgrade from %s restarted the agent: %t\n", from, pod.UID != oldPod)
		// A changed spec shows that the new operator has taken over the instance.
		apply(manifest("after"))
		Eventually(variables).Should(HaveKeyWithValue("FROM_USER", "after"))
		rolledOut(ns, name)
		waitForInstanceReady(ctx, c, ns, name, idempotencyReadyWait)

		By("checking what the instance kept")
		inst := &hermesv1.HermesInstance{}
		Expect(c.Get(ctx, key, inst)).To(Succeed())
		Expect(inst.Status.ObservedGeneration).To(Equal(inst.Generation))
		Expect(envValues(inst.Spec.Env, "FROM_AGENT")).To(Equal(map[string]string{"FROM_AGENT": "before"}))
		volume := claim.Spec.VolumeName
		uid := claim.UID
		Expect(c.Get(ctx, types.NamespacedName{Namespace: ns, Name: name + "-data"}, claim)).To(Succeed())
		Expect(claim.UID).To(Equal(uid), "the data volume claim was replaced")
		Expect(claim.Spec.VolumeName).To(Equal(volume))
		Expect(inPod("cat /opt/data/conformance-marker")).To(Equal("kept"))
	})
})

func rolledOut(ns, name string) {
	GinkgoHelper()
	out, err := kubectl("-n", ns, "rollout", "status", "statefulset/"+name, "--timeout=5m")
	Expect(err).ToNot(HaveOccurred(), out)
}
