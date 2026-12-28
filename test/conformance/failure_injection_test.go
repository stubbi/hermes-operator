package conformance

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	hermesv1 "github.com/paperclipinc/hermes-operator/api/v1"
)

const operatorNamespace = "hermes-system"

// The operator gets no chance to clean up: its process receives SIGKILL on the
// kind node while it works through a batch of instances.
var _ = Describe("failure injection", func() {
	const (
		rounds = 4 // the first one creates the batch, the others change it
		batch  = 60
	)

	It("finishes its work after a SIGKILL and leaves the running agent alone", func() {
		ctx := context.Background()
		c := newClient()
		ns := freshNamespace("failure")
		DeferCleanup(deleteNamespace, ns)

		persistent := true
		instance := func(name string, suspended bool) *hermesv1.HermesInstance {
			inst := &hermesv1.HermesInstance{}
			inst.Name, inst.Namespace = name, ns
			inst.Spec.Suspended = suspended
			inst.Spec.Image = hermesv1.ImageSpec{Repository: "ghcr.io/stubbi/hermes-agent", Tag: "v0.16.0"}
			inst.Spec.Storage.Persistence.Enabled = &persistent
			inst.Spec.Storage.Persistence.Size = "1Gi"
			inst.Spec.Env = []corev1.EnvVar{{Name: "ROUND", Value: "0"}}
			return inst
		}
		// done counts the instances of the batch whose StatefulSet has the value.
		done := func(value string) (n int) {
			var list appsv1.StatefulSetList
			if err := c.List(ctx, &list, client.InNamespace(ns)); err != nil {
				return -1
			}
			for _, sts := range list.Items {
				if strings.HasPrefix(sts.Name, "batch-") && envValues(sts.Spec.Template.Spec.Containers[0].Env, "ROUND")["ROUND"] == value {
					n++
				}
			}
			return n
		}

		// The kubelet waits longer after each crash of a container, up to 5
		// minutes. A new pod starts without that delay.
		out, err := kubectl("-n", operatorNamespace, "rollout", "restart", "deploy/hermes-operator")
		Expect(err).ToNot(HaveOccurred(), out)
		out, err = kubectl("-n", operatorNamespace, "rollout", "status", "deploy/hermes-operator", "--timeout=2m")
		Expect(err).ToNot(HaveOccurred(), out)

		// Tried again while the webhooks of the new pod start.
		Eventually(func() error { return c.Create(ctx, instance("running", false)) }).Should(Succeed())
		waitForInstanceReady(ctx, c, ns, "running", idempotencyReadyWait)
		agent := &corev1.Pod{}
		Expect(c.Get(ctx, types.NamespacedName{Namespace: ns, Name: "running-0"}, agent)).To(Succeed())
		before, err := captureFingerprint(ctx, c, ns, "running")
		Expect(err).ToNot(HaveOccurred())

		interrupted := map[bool]int{} // by "is this the round that creates the batch"
		for round := range rounds {
			value := fmt.Sprint(round)
			By("killing the operator while it works on round " + value)
			// All at once, so that the kill finds work left. It is tried again as
			// a whole: after the previous kill the webhooks need a moment.
			Eventually(func() error {
				errs := make([]error, batch)
				var wg sync.WaitGroup
				for i := range batch {
					wg.Go(func() {
						// Suspended instances get every object but no pod.
						inst := instance(fmt.Sprintf("batch-%d", i), true)
						if round == 0 {
							errs[i] = client.IgnoreAlreadyExists(c.Create(ctx, inst))
							return
						}
						patch := fmt.Sprintf(`{"spec":{"env":[{"name":"ROUND","value":%q}]}}`, value)
						errs[i] = c.Patch(ctx, inst, client.RawPatch(types.MergePatchType, []byte(patch)))
					})
				}
				wg.Wait()
				return errors.Join(errs...)
			}).Should(Succeed())
			restarts := operatorRestarts(ctx, c)
			killOperator()
			n := done(value)
			fmt.Fprintf(GinkgoWriter, "round %s: %d of %d instances were done at the kill\n", value, n, batch)
			if n < batch {
				interrupted[round == 0]++
			}
			Eventually(func() int32 { return operatorRestarts(ctx, c) }).Should(BeNumerically(">", restarts))
			Eventually(func() int { return done(value) }).Should(Equal(batch))
		}
		Expect(interrupted[true]).To(BeNumerically(">", 0), "the kill came after all instances were created")
		Expect(interrupted[false]).To(BeNumerically(">", 0), "every kill came after all changes were done")

		By("checking what is left")
		for i := range batch {
			_, err := captureFingerprint(ctx, c, ns, fmt.Sprintf("batch-%d", i))
			Expect(err).ToNot(HaveOccurred())
		}
		waitForInstanceReady(ctx, c, ns, "running", idempotencyReadyWait)
		after, err := captureFingerprint(ctx, c, ns, "running")
		Expect(err).ToNot(HaveOccurred())
		expectFingerprintUnchanged(before, after)
		same := &corev1.Pod{}
		Expect(c.Get(ctx, client.ObjectKeyFromObject(agent), same)).To(Succeed())
		Expect(same.UID).To(Equal(agent.UID), "the agent's pod was replaced")
		Expect(same.Status.ContainerStatuses[0].RestartCount).To(Equal(agent.Status.ContainerStatuses[0].RestartCount))
	})
})

// killOperator sends SIGKILL from the kind node. A forced pod deletion would not
// do: the kubelet still gives the process a short grace period.
func killOperator() {
	GinkgoHelper()
	node := os.Getenv("CONFORMANCE_KIND_NODE")
	if node == "" {
		node = "hermes-conformance-control-plane"
	}
	out, err := run("docker", "exec", node, "pkill", "-KILL", "-x", "manager")
	Expect(err).ToNot(HaveOccurred(), "kill the operator on node %s: %s", node, out)
}

func operatorRestarts(ctx context.Context, c client.Client) int32 {
	var pods corev1.PodList
	if err := c.List(ctx, &pods, client.InNamespace(operatorNamespace), client.MatchingLabels{"app.kubernetes.io/name": "hermes-operator"}); err != nil {
		return -1
	}
	var n int32
	for _, pod := range pods.Items {
		if pod.DeletionTimestamp != nil {
			continue
		}
		for _, s := range pod.Status.ContainerStatuses {
			n += s.RestartCount
		}
	}
	return n
}
