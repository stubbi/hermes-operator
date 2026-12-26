package conformance

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

const (
	fpNamespace = "hermes-fingerprint"
	fpName      = "hermes"
)

// fpLabels are the fingerprint labels, in the order captureFingerprint reads them.
var fpLabels = []string{
	"StatefulSet",
	"Service",
	"WorkspaceConfigMap",
	"GatewayConfigMap",
	"PersistentVolumeClaim",
}

// fpFixture is a fake cluster holding every object a fingerprint reads. Reads
// can be made to fail per label through faults, so tests can simulate Forbidden,
// transport failures, and stalled API calls without a live cluster.
type fpFixture struct {
	c      client.Client
	faults map[string]func(context.Context) error
}

func newFingerprintFixture(t *testing.T) *fpFixture {
	t.Helper()
	f := &fpFixture{faults: map[string]func(context.Context) error{}}
	c := fake.NewClientBuilder().
		WithScheme(clientgoscheme.Scheme).
		WithObjects(
			&appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Namespace: fpNamespace, Name: fpName}},
			&corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: fpNamespace, Name: fpName}},
			&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: fpNamespace, Name: fpName + "-workspace"}},
			&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: fpNamespace, Name: fpName + "-config"}},
			&corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Namespace: fpNamespace, Name: fpName + "-data"}},
		).
		WithInterceptorFuncs(interceptor.Funcs{Get: f.get}).
		Build()
	f.c = c
	return f
}

func (f *fpFixture) get(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if fault, ok := f.faults[fpLabelFor(obj, key)]; ok {
		return fault(ctx)
	}
	return c.Get(ctx, key, obj, opts...)
}

// fpLabelFor maps a Get target onto the fingerprint label it serves.
func fpLabelFor(obj client.Object, key client.ObjectKey) string {
	switch obj.(type) {
	case *appsv1.StatefulSet:
		return "StatefulSet"
	case *corev1.Service:
		return "Service"
	case *corev1.PersistentVolumeClaim:
		return "PersistentVolumeClaim"
	case *corev1.ConfigMap:
		if strings.HasSuffix(key.Name, "-workspace") {
			return "WorkspaceConfigMap"
		}
		return "GatewayConfigMap"
	}
	return "unknown"
}

// fpObjectFor returns an empty object of the kind behind a fingerprint label.
func fpObjectFor(label string) client.Object {
	switch label {
	case "StatefulSet":
		return &appsv1.StatefulSet{}
	case "Service":
		return &corev1.Service{}
	case "PersistentVolumeClaim":
		return &corev1.PersistentVolumeClaim{}
	default:
		return &corev1.ConfigMap{}
	}
}

// fpNameFor returns the object name behind a fingerprint label.
func fpNameFor(label string) string {
	switch label {
	case "WorkspaceConfigMap":
		return fpName + "-workspace"
	case "GatewayConfigMap":
		return fpName + "-config"
	case "PersistentVolumeClaim":
		return fpName + "-data"
	}
	return fpName
}

func fpForbidden(context.Context) error {
	return apierrors.NewForbidden(schema.GroupResource{Resource: "objects"}, fpName, errors.New("RBAC: denied"))
}

func fpTransport(context.Context) error {
	return errors.New("dial tcp 10.0.0.1:6443: connect: connection refused")
}

func fpStall(ctx context.Context) error {
	<-ctx.Done()
	return ctx.Err()
}

func TestCaptureFingerprintFailsOnUnexpectedReadErrors(t *testing.T) {
	ctx := context.Background()

	t.Run("stable objects produce matching fingerprints", func(t *testing.T) {
		f := newFingerprintFixture(t)
		before, err := captureFingerprint(ctx, f.c, fpNamespace, fpName)
		if err != nil {
			t.Fatalf("baseline capture failed: %v", err)
		}
		after, err := captureFingerprint(ctx, f.c, fpNamespace, fpName)
		if err != nil {
			t.Fatalf("second capture failed: %v", err)
		}
		if diffs := fingerprintDiffs(before, after); len(diffs) != 0 {
			t.Fatalf("expected no diffs for stable objects, got %v", diffs)
		}
	})

	t.Run("changed object is reported as a diff", func(t *testing.T) {
		f := newFingerprintFixture(t)
		before, err := captureFingerprint(ctx, f.c, fpNamespace, fpName)
		if err != nil {
			t.Fatalf("baseline capture failed: %v", err)
		}
		svc := &corev1.Service{}
		if err := f.c.Get(ctx, client.ObjectKey{Namespace: fpNamespace, Name: fpName}, svc); err != nil {
			t.Fatalf("get service: %v", err)
		}
		svc.Labels = map[string]string{"changed": "true"}
		if err := f.c.Update(ctx, svc); err != nil {
			t.Fatalf("update service: %v", err)
		}
		after, err := captureFingerprint(ctx, f.c, fpNamespace, fpName)
		if err != nil {
			t.Fatalf("second capture failed: %v", err)
		}
		diffs := fingerprintDiffs(before, after)
		if !containsSubstring(diffs, "Service.metadata.resourceVersion changed") {
			t.Fatalf("expected a Service resourceVersion diff, got %v", diffs)
		}
	})

	// Forbidden and transport failures must fail the capture whichever snapshot
	// they hit. Before the fix, the failed tuple stayed zero and compared equal.
	for _, label := range fpLabels {
		for _, fault := range []struct {
			name string
			fn   func(context.Context) error
		}{
			{"forbidden", fpForbidden},
			{"transport", fpTransport},
		} {
			t.Run("first snapshot "+fault.name+" on "+label+" fails", func(t *testing.T) {
				f := newFingerprintFixture(t)
				f.faults[label] = fault.fn
				_, err := captureFingerprint(ctx, f.c, fpNamespace, fpName)
				requireReadError(t, err, label)
			})

			t.Run("second snapshot "+fault.name+" on "+label+" fails", func(t *testing.T) {
				f := newFingerprintFixture(t)
				if _, err := captureFingerprint(ctx, f.c, fpNamespace, fpName); err != nil {
					t.Fatalf("baseline capture failed: %v", err)
				}
				f.faults[label] = fault.fn
				_, err := captureFingerprint(ctx, f.c, fpNamespace, fpName)
				requireReadError(t, err, label)
			})
		}
	}

	t.Run("stalled read is bounded by fingerprintReadTimeout", func(t *testing.T) {
		prev := fingerprintReadTimeout
		fingerprintReadTimeout = 20 * time.Millisecond
		t.Cleanup(func() { fingerprintReadTimeout = prev })

		f := newFingerprintFixture(t)
		f.faults["Service"] = fpStall
		start := time.Now()
		_, err := captureFingerprint(ctx, f.c, fpNamespace, fpName)
		if elapsed := time.Since(start); elapsed > 10*time.Second {
			t.Fatalf("stalled read was not bounded, took %s", elapsed)
		}
		requireReadError(t, err, "Service")
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected DeadlineExceeded from stalled read, got %v", err)
		}
	})

	// A required object that disappears must fail the capture rather than
	// becoming a zero tuple.
	for _, label := range fpLabels {
		t.Run("required "+label+" disappearance fails", func(t *testing.T) {
			f := newFingerprintFixture(t)
			if _, err := captureFingerprint(ctx, f.c, fpNamespace, fpName); err != nil {
				t.Fatalf("baseline capture failed: %v", err)
			}
			obj := fpObjectFor(label)
			obj.SetNamespace(fpNamespace)
			obj.SetName(fpNameFor(label))
			if err := f.c.Delete(ctx, obj); err != nil {
				t.Fatalf("delete %s: %v", label, err)
			}
			_, err := captureFingerprint(ctx, f.c, fpNamespace, fpName)
			requireReadError(t, err, label)
			if !strings.Contains(err.Error(), "required "+label) {
				t.Fatalf("expected a required-object error for %s, got %v", label, err)
			}
		})
	}

	t.Run("allowed optional absence is not an error", func(t *testing.T) {
		f := newFingerprintFixture(t)
		if err := f.c.Delete(ctx, &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{
			Namespace: fpNamespace, Name: fpName + "-data",
		}}); err != nil {
			t.Fatalf("delete pvc: %v", err)
		}

		before, err := captureWithOptional(ctx, f.c, "PersistentVolumeClaim")
		if err != nil {
			t.Fatalf("optional absence returned an error: %v", err)
		}
		if before.PVC.Present {
			t.Fatalf("expected optional PVC to be reported absent")
		}
		after, err := captureWithOptional(ctx, f.c, "PersistentVolumeClaim")
		if err != nil {
			t.Fatalf("second capture with optional absence returned an error: %v", err)
		}
		if diffs := fingerprintDiffs(before, after); len(diffs) != 0 {
			t.Fatalf("expected no diffs for stable optional absence, got %v", diffs)
		}
	})

	t.Run("optional object appearing is reported as a diff", func(t *testing.T) {
		f := newFingerprintFixture(t)
		if err := f.c.Delete(ctx, &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{
			Namespace: fpNamespace, Name: fpName + "-data",
		}}); err != nil {
			t.Fatalf("delete pvc: %v", err)
		}
		before, err := captureWithOptional(ctx, f.c, "PersistentVolumeClaim")
		if err != nil {
			t.Fatalf("optional absence returned an error: %v", err)
		}
		if err := f.c.Create(ctx, &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{
			Namespace: fpNamespace, Name: fpName + "-data",
		}}); err != nil {
			t.Fatalf("create pvc: %v", err)
		}
		after, err := captureWithOptional(ctx, f.c, "PersistentVolumeClaim")
		if err != nil {
			t.Fatalf("capture after creation returned an error: %v", err)
		}
		diffs := fingerprintDiffs(before, after)
		if !containsSubstring(diffs, "PVC presence changed") {
			t.Fatalf("expected a PVC presence diff, got %v", diffs)
		}
	})
}

// captureWithOptional reads the fingerprint with one label treated as optional.
// It mirrors captureFingerprint so the optional path is exercised directly.
func captureWithOptional(ctx context.Context, c client.Client, optionalLabel string) (resourceFingerprint, error) {
	var fp resourceFingerprint
	slots := fingerprintSlots(&fp, fpNamespace, fpName)
	for i := range slots {
		if slots[i].label == optionalLabel {
			slots[i].optional = true
		}
	}
	err := readFingerprintSlots(ctx, c, slots)
	return fp, err
}

func requireReadError(t *testing.T, err error, label string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected an error for %s, got nil (a failed read must not compare equal)", label)
	}
	if !strings.Contains(err.Error(), label+" ") {
		t.Fatalf("expected error to name %s, got: %v", label, err)
	}
}

func containsSubstring(items []string, sub string) bool {
	for _, s := range items {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}
