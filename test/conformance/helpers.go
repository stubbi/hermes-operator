package conformance

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"

	hermesv1 "github.com/paperclipinc/hermes-operator/api/v1"
)

func run(cmd string, args ...string) (string, error) {
	c := exec.Command(cmd, args...)
	b, err := c.CombinedOutput()
	return string(b), err
}

func runStdin(cmd string, args []string, stdin string) (string, error) {
	c := exec.Command(cmd, args...)
	c.Stdin = strings.NewReader(stdin)
	b, err := c.CombinedOutput()
	return string(b), err
}

func kubectl(args ...string) (string, error) { return run("kubectl", args...) }

func kubectlApply(yaml string) (string, error) {
	return runStdin("kubectl", []string{"apply", "-f", "-"}, yaml)
}

func kubectlCreate(yaml string) (string, error) {
	return runStdin("kubectl", []string{"create", "-f", "-"}, yaml)
}

func kubectlDelete(yaml string) (string, error) {
	return runStdin("kubectl", []string{"delete", "--ignore-not-found", "-f", "-"}, yaml)
}

// kubectlDeleteNoWait deletes without blocking on finalizers. Used for per-entry
// cleanup in the idempotency corpus: some fixtures (e.g. backup-enabled) install
// an on-delete finalizer whose snapshot Job cannot complete with placeholder
// credentials, so a default `kubectl delete` (which waits for the finalizer)
// would hang and starve the remaining corpus entries. The ephemeral cluster is
// torn down at the end, so leaving a terminating instance behind is harmless.
func kubectlDeleteNoWait(yaml string) (string, error) {
	return runStdin("kubectl", []string{"delete", "--ignore-not-found", "--wait=false", "-f", "-"}, yaml)
}

func clientcmdPath() string {
	if p := os.Getenv("KUBECONFIG"); p != "" {
		return p
	}
	home, _ := os.UserHomeDir()
	return home + "/.kube/config"
}

func newClient() client.Client {
	cfg, err := clientcmd.BuildConfigFromFlags("", clientcmdPath())
	Expect(err).ToNot(HaveOccurred())
	cfg.QPS = -1 // no client-side limit: failure injection must outpace the operator
	scheme := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(hermesv1.AddToScheme(scheme))
	c, err := client.New(cfg, client.Options{Scheme: scheme})
	Expect(err).ToNot(HaveOccurred())
	return c
}

func newKubeClient() *kubernetes.Clientset {
	cfg, err := clientcmd.BuildConfigFromFlags("", clientcmdPath())
	Expect(err).ToNot(HaveOccurred())
	cs, err := kubernetes.NewForConfig(cfg)
	Expect(err).ToNot(HaveOccurred())
	return cs
}

func waitForInstanceReady(ctx context.Context, c client.Client, ns, name string, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		inst := &hermesv1.HermesInstance{}
		err := c.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, inst)
		if err == nil && hasReadyTrue(inst) {
			return
		}
		time.Sleep(2 * time.Second)
	}
	dumpInstanceDiagnostics(ns, name)
	Fail(fmt.Sprintf("HermesInstance %s/%s did not become Ready within %s", ns, name, timeout))
}

// dumpInstanceDiagnostics best-effort prints cluster state for a HermesInstance
// that failed to become Ready, so the CI log shows *where* it is stuck (init
// container errors, image pull, crash loop, or simply still-progressing) instead
// of a bare timeout. Shells out to kubectl against the suite's kubeconfig.
func dumpInstanceDiagnostics(ns, name string) {
	kc := clientcmdPath()
	sel := "app.kubernetes.io/instance=" + name
	steps := [][]string{
		{"-n", ns, "get", "hermesinstance", name, "-o", "yaml"},
		{"-n", ns, "get", "pods,sts", "-o", "wide"},
		{"-n", ns, "describe", "pods", "-l", sel},
		{"-n", ns, "get", "events", "--sort-by=.lastTimestamp"},
	}
	fmt.Fprintf(GinkgoWriter, "\n===== diagnostics for %s/%s (not Ready) =====\n", ns, name)
	for _, s := range steps {
		args := append([]string{"--kubeconfig", kc}, s...)
		out, _ := run("kubectl", args...)
		fmt.Fprintf(GinkgoWriter, "\n----- kubectl %s -----\n%s\n", strings.Join(s, " "), out)
	}
	// Init-container logs reveal the exact failure (e.g. init-uv cp / uv sync).
	for _, ic := range []string{"init-apt", "init-uv", "init-pip"} {
		out, _ := run("kubectl", "--kubeconfig", kc, "-n", ns, "logs",
			"-l", sel, "-c", ic, "--tail", "50", "--prefix")
		fmt.Fprintf(GinkgoWriter, "\n----- logs %s -----\n%s\n", ic, out)
	}
	fmt.Fprintf(GinkgoWriter, "===== end diagnostics =====\n")
}

func hasReadyTrue(inst *hermesv1.HermesInstance) bool {
	for _, cond := range inst.Status.Conditions {
		if cond.Type == "Ready" && cond.Status == "True" {
			return true
		}
	}
	return false
}

func forceRequeue(ctx context.Context, c client.Client, ns, name string) {
	inst := &hermesv1.HermesInstance{}
	Expect(c.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, inst)).To(Succeed())
	if inst.Annotations == nil {
		inst.Annotations = map[string]string{}
	}
	inst.Annotations["hermes.agent/conformance-poke"] = fmt.Sprintf("%d", time.Now().UnixNano())
	Expect(c.Update(ctx, inst)).To(Succeed())
}

// fingerprintReadTimeout bounds each individual API read made while capturing
// a fingerprint, so a stalled API server cannot consume the whole suite timeout.
// It is a var so tests can shorten it.
var fingerprintReadTimeout = 15 * time.Second

type metaTuple struct {
	// Present is false only for an optional object that does not exist.
	Present         bool
	Generation      int64
	ResourceVersion string
}

type resourceFingerprint struct {
	StatefulSet        metaTuple
	Service            metaTuple
	WorkspaceConfigMap metaTuple
	GatewayConfigMap   metaTuple
	PVC                metaTuple
}

// fingerprintSlot describes one object to read into a fingerprint tuple.
type fingerprintSlot struct {
	label    string
	key      types.NamespacedName
	obj      client.Object
	optional bool
	dest     *metaTuple
}

// fingerprintSlots lists the objects that make up a resourceFingerprint. All are
// required: the reconciler creates each of them for a Ready HermesInstance, so a
// missing one means the canary no longer observes what it claims to observe.
func fingerprintSlots(fp *resourceFingerprint, ns, name string) []fingerprintSlot {
	return []fingerprintSlot{
		{label: "StatefulSet", key: types.NamespacedName{Namespace: ns, Name: name}, obj: &appsv1.StatefulSet{}, dest: &fp.StatefulSet},
		{label: "Service", key: types.NamespacedName{Namespace: ns, Name: name}, obj: &corev1.Service{}, dest: &fp.Service},
		{label: "WorkspaceConfigMap", key: types.NamespacedName{Namespace: ns, Name: name + "-workspace"}, obj: &corev1.ConfigMap{}, dest: &fp.WorkspaceConfigMap},
		{label: "GatewayConfigMap", key: types.NamespacedName{Namespace: ns, Name: name + "-config"}, obj: &corev1.ConfigMap{}, dest: &fp.GatewayConfigMap},
		{label: "PersistentVolumeClaim", key: types.NamespacedName{Namespace: ns, Name: name + "-data"}, obj: &corev1.PersistentVolumeClaim{}, dest: &fp.PVC},
	}
}

// captureFingerprint reads every fingerprinted object. Any read error other than
// NotFound on an object is returned, as is a NotFound on a required object. The
// returned error aggregates every failing read so one run reports all of them.
func captureFingerprint(ctx context.Context, c client.Client, ns, name string) (resourceFingerprint, error) {
	var fp resourceFingerprint
	err := readFingerprintSlots(ctx, c, fingerprintSlots(&fp, ns, name))
	return fp, err
}

func readFingerprintSlots(ctx context.Context, c client.Client, slots []fingerprintSlot) error {
	var errs []error
	for _, s := range slots {
		readCtx, cancel := context.WithTimeout(ctx, fingerprintReadTimeout)
		err := c.Get(readCtx, s.key, s.obj)
		cancel()
		switch {
		case err == nil:
			*s.dest = metaTuple{
				Present:         true,
				Generation:      s.obj.GetGeneration(),
				ResourceVersion: s.obj.GetResourceVersion(),
			}
		case apierrors.IsNotFound(err) && s.optional:
			*s.dest = metaTuple{}
		case apierrors.IsNotFound(err):
			errs = append(errs, fmt.Errorf("required %s %s not found: %w", s.label, s.key, err))
		default:
			errs = append(errs, fmt.Errorf("reading %s %s failed: %w", s.label, s.key, err))
		}
	}
	return errors.Join(errs...)
}

// fingerprintDiffs returns one line per tuple field that differs between two
// snapshots. An empty result means the fingerprints match.
func fingerprintDiffs(before, after resourceFingerprint) []string {
	var diffs []string
	check := func(fieldName string, b, a metaTuple) {
		if a.Present != b.Present {
			diffs = append(diffs, fmt.Sprintf("%s presence changed: %t -> %t (idempotency broken)", fieldName, b.Present, a.Present))
		}
		if a.Generation != b.Generation {
			diffs = append(diffs, fmt.Sprintf("%s.metadata.generation changed: %d -> %d (idempotency broken)", fieldName, b.Generation, a.Generation))
		}
		if a.ResourceVersion != b.ResourceVersion {
			diffs = append(diffs, fmt.Sprintf("%s.metadata.resourceVersion changed: %s -> %s (idempotency broken)", fieldName, b.ResourceVersion, a.ResourceVersion))
		}
	}
	check("StatefulSet", before.StatefulSet, after.StatefulSet)
	check("Service", before.Service, after.Service)
	check("WorkspaceConfigMap", before.WorkspaceConfigMap, after.WorkspaceConfigMap)
	check("GatewayConfigMap", before.GatewayConfigMap, after.GatewayConfigMap)
	check("PVC", before.PVC, after.PVC)
	return diffs
}

func expectFingerprintUnchanged(before, after resourceFingerprint) {
	diffs := fingerprintDiffs(before, after)
	Expect(diffs).To(BeEmpty(), "resource fingerprint changed:\n%s", strings.Join(diffs, "\n"))
}

func readFile(path string) string {
	b, err := os.ReadFile(path)
	Expect(err).ToNot(HaveOccurred(), "reading %s", path)
	return string(b)
}

// IsNotFoundError returns true if err is a Kubernetes not-found error.
func IsNotFoundError(err error) bool { return apierrors.IsNotFound(err) }

func freshNamespace(prefix string) string {
	ns := fmt.Sprintf("%s-%d", prefix, time.Now().UnixNano())
	out, err := kubectl("create", "namespace", ns)
	Expect(err).ToNot(HaveOccurred(), "create ns: %s", out)
	return ns
}

func deleteNamespace(ns string) {
	_, _ = kubectl("delete", "namespace", ns, "--ignore-not-found", "--wait=false")
}

// Quiet "imported and not used" linter for vendored types referenced in
// (yet-unwritten) sibling test files. Safe to remove later.
var _ = newKubeClient
var _ = kubectlApply
var _ = kubectlDelete
var _ = IsNotFoundError
var _ = kubectlCreate
var _ = readFile
var _ = waitForInstanceReady
var _ = forceRequeue
var _ = freshNamespace
var _ = deleteNamespace
