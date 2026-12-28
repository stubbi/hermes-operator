package conformance

import (
	"context"
	"fmt"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	hermesv1 "github.com/paperclipinc/hermes-operator/api/v1"
)

// Two writers with their own field managers work on one instance: a GitOps tool
// that applies its manifest again on every sync, and HermesSelfConfig. Each must
// keep its fields, and the two must not fight.
var _ = Describe("GitOps coexistence", func() {
	const (
		name   = "gitops"
		rounds = 10
		syncs  = 5
	)

	It("keeps synced and self-configured fields apart", func() {
		ctx := context.Background()
		c := newClient()
		ns := freshNamespace("gitops")
		DeferCleanup(deleteNamespace, ns)

		// What Flux does: a server-side apply with its own field manager that
		// takes over conflicting fields.
		sync := func(value string) {
			GinkgoHelper()
			out, err := runStdin("kubectl", []string{"apply", "--server-side", "--force-conflicts",
				"--field-manager=kustomize-controller", "-n", ns, "-f", "-"}, fmt.Sprintf(`
apiVersion: hermes.agent/v1
kind: HermesInstance
metadata: {name: %s}
spec:
  image: {repository: ghcr.io/stubbi/hermes-agent, tag: v0.16.0}
  storage: {persistence: {enabled: true, size: 1Gi}}
  selfConfigure: {enabled: true, protectedKeys: [image], allowedActions: [envVars]}
  env: [{name: FROM_GIT, value: %q}]
`, name, value))
			Expect(err).ToNot(HaveOccurred(), out)
		}
		request := func(id, variable, value string) *hermesv1.HermesSelfConfig {
			GinkgoHelper()
			sc := &hermesv1.HermesSelfConfig{}
			sc.Name, sc.Namespace = id, ns
			sc.Spec.InstanceRef = name
			sc.Spec.AddEnvVars = []hermesv1.SelfConfigEnvVar{{Name: variable, Value: value}}
			Expect(c.Create(ctx, sc)).To(Succeed())
			Eventually(func(g Gomega) {
				g.Expect(c.Get(ctx, client.ObjectKeyFromObject(sc), sc)).To(Succeed())
				g.Expect(sc.Status.Phase).To(BeElementOf(hermesv1.SelfConfigPhaseApplied, hermesv1.SelfConfigPhaseDenied))
			}).WithTimeout(time.Minute).Should(Succeed())
			return sc
		}
		key := types.NamespacedName{Namespace: ns, Name: name}
		instance := func() *hermesv1.HermesInstance {
			GinkgoHelper()
			inst := &hermesv1.HermesInstance{}
			Expect(c.Get(ctx, key, inst)).To(Succeed())
			return inst
		}
		inPod := func() map[string]string {
			sts := &appsv1.StatefulSet{}
			if err := c.Get(ctx, key, sts); err != nil {
				return nil
			}
			return envValues(sts.Spec.Template.Spec.Containers[0].Env, "FROM_GIT", "FROM_AGENT")
		}

		sync("1")
		By(fmt.Sprintf("changing its own variable %d times with %d syncs after each", rounds, syncs))
		var want map[string]string
		for round := range rounds {
			value := fmt.Sprint(round)
			sc := request("add-"+value, "FROM_AGENT", value)
			Expect(sc.Status.Phase).To(Equal(hermesv1.SelfConfigPhaseApplied), sc.Status.DenyReason)
			want = map[string]string{"FROM_GIT": "1", "FROM_AGENT": value}
			generation := instance().Generation
			for range syncs {
				sync("1")
				inst := instance()
				Expect(envValues(inst.Spec.Env, "FROM_GIT", "FROM_AGENT")).To(Equal(want))
				Expect(inst.Generation).To(Equal(generation), "a sync without a change must not change the spec")
			}
		}
		Eventually(inPod).WithTimeout(time.Minute).Should(Equal(want))

		By("syncing a change from Git")
		sync("2")
		want["FROM_GIT"] = "2"
		Eventually(inPod).WithTimeout(time.Minute).Should(Equal(want))

		By("refusing a request for a field that Git owns")
		sc := request("take-over", "FROM_GIT", "3")
		Expect(sc.Status.Phase).To(Equal(hermesv1.SelfConfigPhaseDenied))
		Expect(envValues(instance().Spec.Env, "FROM_GIT", "FROM_AGENT")).To(Equal(want))
	})
})

// envValues returns the values of the named variables that are set.
func envValues(env []corev1.EnvVar, names ...string) map[string]string {
	values := map[string]string{}
	for _, e := range env {
		for _, n := range names {
			if e.Name == n {
				values[n] = e.Value
			}
		}
	}
	return values
}
