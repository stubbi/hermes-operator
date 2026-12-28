package controller

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	hermesv1 "github.com/paperclipinc/hermes-operator/api/v1"
	"github.com/paperclipinc/hermes-operator/internal/oci"
	"github.com/paperclipinc/hermes-operator/internal/resources"
)

// +kubebuilder:rbac:groups="",resources=events,verbs=get;list;watch

// AutoUpdateReconciler drives OCI-registry polling and rollouts.
type AutoUpdateReconciler struct {
	client.Client
	Scheme   *runtime.Scheme
	Recorder record.EventRecorder
	Registry oci.Registry
	Backup   *BackupReconciler
	Now      func() time.Time // injectable for tests
}

const rolloutWindow = 5 * time.Minute

func (a *AutoUpdateReconciler) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

// Reconcile drives the autoupdate state machine for one instance.
func (a *AutoUpdateReconciler) Reconcile(ctx context.Context, inst *hermesv1.HermesInstance) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	if !inst.Spec.AutoUpdate.Enabled {
		return ctrl.Result{}, a.forgetRollout(ctx, inst)
	}
	if a.Registry == nil {
		return ctrl.Result{}, nil
	}
	if inst.Spec.Image.Digest != "" {
		// A digest pins the image, so there is no tag to move.
		return ctrl.Result{}, nil
	}

	if inst.Status.AutoUpdate.TargetTag != "" {
		return a.driveRollout(ctx, inst)
	}
	if err := a.removeFailedPods(ctx, inst); err != nil {
		return ctrl.Result{}, fmt.Errorf("remove failed pods: %w", err)
	}

	interval, err := parsePollInterval(inst.Spec.AutoUpdate.PollInterval)
	if err != nil {
		logger.Error(err, "invalid pollInterval; using 1h")
		interval = time.Hour
	}
	if inst.Status.AutoUpdate.LastCheckTime != nil &&
		a.now().Sub(inst.Status.AutoUpdate.LastCheckTime.Time) < interval {
		return ctrl.Result{RequeueAfter: interval}, nil
	}

	repo := inst.Spec.AutoUpdate.Source.Registry
	if repo == "" {
		repo = inst.Spec.Image.Repository
	}
	tags, err := a.Registry.ListTags(ctx, repo)
	if err != nil {
		a.Recorder.Eventf(inst, corev1.EventTypeWarning, "AutoUpdateListTagsFailed",
			"Could not list tags for %s: %v", repo, err)
		now := metav1.NewTime(a.now())
		inst.Status.AutoUpdate.LastCheckTime = &now
		if statusErr := a.Status().Update(ctx, inst); statusErr != nil {
			return ctrl.Result{}, statusErr
		}
		return ctrl.Result{RequeueAfter: interval}, nil
	}

	channel := inst.Spec.AutoUpdate.Source.Channel
	if channel == "" {
		channel = oci.DefaultChannel(inst.Spec.Image.Tag)
	}

	best, err := oci.HighestMatching(tags, channel)
	now := metav1.NewTime(a.now())
	inst.Status.AutoUpdate.LastCheckTime = &now
	if err != nil {
		if errors.Is(err, oci.ErrNoMatchingTag) {
			meta.SetStatusCondition(&inst.Status.Conditions, metav1.Condition{
				Type:               hermesv1.ConditionAutoUpdated,
				Status:             metav1.ConditionFalse,
				Reason:             "NoMatchingTag",
				Message:            fmt.Sprintf("no tag in %s matches channel %q", repo, channel),
				ObservedGeneration: inst.Generation,
			})
			if err := a.Status().Update(ctx, inst); err != nil {
				return ctrl.Result{}, err
			}
			return ctrl.Result{RequeueAfter: interval}, nil
		}
		return ctrl.Result{}, fmt.Errorf("HighestMatching: %w", err)
	}

	if best == inst.Status.AutoUpdate.LastFailedTag {
		meta.SetStatusCondition(&inst.Status.Conditions, metav1.Condition{
			Type:               hermesv1.ConditionAutoUpdated,
			Status:             metav1.ConditionFalse,
			Reason:             "SuppressedKnownFailure",
			Message:            fmt.Sprintf("not retrying tag %s (recorded in lastFailedTag)", best),
			ObservedGeneration: inst.Generation,
		})
		if err := a.Status().Update(ctx, inst); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{RequeueAfter: interval}, nil
	}

	current := resources.SettledImageTag(inst)
	if !isNewer(best, current) {
		meta.SetStatusCondition(&inst.Status.Conditions, metav1.Condition{
			Type:               hermesv1.ConditionAutoUpdated,
			Status:             metav1.ConditionTrue,
			Reason:             "UpToDate",
			Message:            fmt.Sprintf("current tag %s is the highest in channel %q", current, channel),
			ObservedGeneration: inst.Generation,
		})
		if err := a.Status().Update(ctx, inst); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{RequeueAfter: interval}, nil
	}

	return a.startRollout(ctx, inst, best)
}

// isNewer reports whether candidate should replace current. A current tag that
// is not a version cannot be ordered, so any other tag counts as newer.
func isNewer(candidate, current string) bool {
	currentVersion, err := semver.NewVersion(current)
	if err != nil {
		return candidate != current
	}
	candidateVersion, err := semver.NewVersion(candidate)
	return err == nil && candidateVersion.GreaterThan(currentVersion)
}

// forgetRollout drops what auto-update decided once it is switched off. The
// instance is back on spec.image.tag then, and switching auto-update on again
// has to start from there.
func (a *AutoUpdateReconciler) forgetRollout(ctx context.Context, inst *hermesv1.HermesInstance) error {
	au := &inst.Status.AutoUpdate
	if au.TargetTag == "" && au.CurrentTag == "" && au.RolloutDeadline == nil {
		return nil
	}
	au.TargetTag = ""
	au.CurrentTag = ""
	au.RolloutDeadline = nil
	au.ProbeFailures = 0
	au.LastCheckTime = nil
	return a.Status().Update(ctx, inst)
}

func (a *AutoUpdateReconciler) startRollout(ctx context.Context, inst *hermesv1.HermesInstance, targetTag string) (ctrl.Result, error) {
	needsBackup := inst.Spec.AutoUpdate.BackupBeforeUpdate == nil || *inst.Spec.AutoUpdate.BackupBeforeUpdate
	if needsBackup && inst.Spec.Backup.S3 != nil && a.Backup != nil {
		_, done, err := a.Backup.RunOneShot(ctx, inst)
		if err != nil {
			a.Recorder.Eventf(inst, corev1.EventTypeWarning, "AutoUpdatePreUpdateBackupFailed",
				"pre-update backup failed: %v: aborting rollout", err)
			return ctrl.Result{RequeueAfter: time.Minute}, nil
		}
		if !done {
			return ctrl.Result{RequeueAfter: 10 * time.Second}, nil
		}
	}

	// The next reconcile renders the StatefulSet with status.autoUpdate.targetTag.
	origCR := inst.DeepCopy()
	if inst.Annotations == nil {
		inst.Annotations = map[string]string{}
	}
	inst.Annotations[hermesv1.AnnotationAutoUpdateTarget] = targetTag
	if err := a.Patch(ctx, inst, client.MergeFrom(origCR)); err != nil {
		return ctrl.Result{}, fmt.Errorf("patch CR annotation: %w", err)
	}

	deadline := metav1.NewTime(a.now().Add(rolloutWindow))
	inst.Status.AutoUpdate.TargetTag = targetTag
	inst.Status.AutoUpdate.RolloutDeadline = &deadline
	inst.Status.AutoUpdate.ProbeFailures = 0
	meta.SetStatusCondition(&inst.Status.Conditions, metav1.Condition{
		Type:               hermesv1.ConditionAutoUpdated,
		Status:             metav1.ConditionFalse,
		Reason:             "RolloutInFlight",
		Message:            fmt.Sprintf("rolling out tag %s", targetTag),
		ObservedGeneration: inst.Generation,
	})
	if err := a.Status().Update(ctx, inst); err != nil {
		return ctrl.Result{}, err
	}
	a.Recorder.Eventf(inst, corev1.EventTypeNormal, "AutoUpdateStarted",
		"rolling out tag %s (deadline %s)", targetTag, deadline.Format(time.RFC3339))
	return ctrl.Result{RequeueAfter: 15 * time.Second}, nil
}

func (a *AutoUpdateReconciler) driveRollout(ctx context.Context, inst *hermesv1.HermesInstance) (ctrl.Result, error) {
	target := inst.Status.AutoUpdate.TargetTag

	sts := &appsv1.StatefulSet{}
	if err := a.Get(ctx, types.NamespacedName{Name: resources.StatefulSetName(inst), Namespace: inst.Namespace}, sts); err != nil {
		return ctrl.Result{}, err
	}

	if runsTag(sts.Spec.Template.Spec, target) && statefulSetRolledOut(sts) {
		return a.confirmRollout(ctx, inst, target)
	}

	failures, err := a.countProbeFailures(ctx, inst)
	if err != nil {
		return ctrl.Result{}, err
	}
	inst.Status.AutoUpdate.ProbeFailures = failures

	threshold := int32(3)
	if inst.Spec.AutoUpdate.Rollback.ProbeFailureThreshold > 0 {
		threshold = inst.Spec.AutoUpdate.Rollback.ProbeFailureThreshold
	}
	rollbackEnabled := inst.Spec.AutoUpdate.Rollback.Enabled == nil || *inst.Spec.AutoUpdate.Rollback.Enabled

	pastDeadline := inst.Status.AutoUpdate.RolloutDeadline != nil &&
		a.now().After(inst.Status.AutoUpdate.RolloutDeadline.Time)

	if rollbackEnabled && (failures >= threshold || pastDeadline) {
		return a.rollback(ctx, inst, target,
			fmt.Sprintf("probe failures %d >= threshold %d (pastDeadline=%v)", failures, threshold, pastDeadline))
	}

	if err := a.Status().Update(ctx, inst); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: 15 * time.Second}, nil
}

func (a *AutoUpdateReconciler) confirmRollout(ctx context.Context, inst *hermesv1.HermesInstance, target string) (ctrl.Result, error) {
	inst.Status.AutoUpdate.LastSuccessTag = target
	inst.Status.AutoUpdate.CurrentTag = target
	inst.Status.AutoUpdate.TargetTag = ""
	inst.Status.AutoUpdate.RolloutDeadline = nil
	inst.Status.AutoUpdate.ProbeFailures = 0
	inst.Status.AutoUpdate.PreUpdateSnapshot = ""
	meta.SetStatusCondition(&inst.Status.Conditions, metav1.Condition{
		Type:               hermesv1.ConditionAutoUpdated,
		Status:             metav1.ConditionTrue,
		Reason:             "Confirmed",
		Message:            fmt.Sprintf("tag %s confirmed at %s", target, a.now().Format(time.RFC3339)),
		ObservedGeneration: inst.Generation,
	})
	meta.RemoveStatusCondition(&inst.Status.Conditions, hermesv1.ConditionAutoUpdateRolledBack)
	if err := a.Status().Update(ctx, inst); err != nil {
		return ctrl.Result{}, err
	}

	if inst.Annotations[hermesv1.AnnotationAutoUpdateTarget] != "" {
		original := inst.DeepCopy()
		delete(inst.Annotations, hermesv1.AnnotationAutoUpdateTarget)
		if err := a.Patch(ctx, inst, client.MergeFrom(original)); err != nil {
			return ctrl.Result{}, err
		}
	}

	a.Recorder.Eventf(inst, corev1.EventTypeNormal, "AutoUpdateConfirmed",
		"tag %s rolled out and passed readiness watch", target)
	return ctrl.Result{}, nil
}

func (a *AutoUpdateReconciler) rollback(ctx context.Context, inst *hermesv1.HermesInstance, failedTag, reason string) (ctrl.Result, error) {
	prev := resources.SettledImageTag(inst)

	inst.Status.AutoUpdate.LastFailedTag = failedTag
	inst.Status.AutoUpdate.TargetTag = ""
	inst.Status.AutoUpdate.RolloutDeadline = nil
	inst.Status.AutoUpdate.CurrentTag = prev
	meta.SetStatusCondition(&inst.Status.Conditions, metav1.Condition{
		Type:               hermesv1.ConditionAutoUpdateRolledBack,
		Status:             metav1.ConditionTrue,
		Reason:             rolledBackReason(failedTag),
		Message:            fmt.Sprintf("tag %s: %s", failedTag, reason),
		ObservedGeneration: inst.Generation,
	})
	meta.SetStatusCondition(&inst.Status.Conditions, metav1.Condition{
		Type:               hermesv1.ConditionAutoUpdated,
		Status:             metav1.ConditionFalse,
		Reason:             "RolledBack",
		Message:            fmt.Sprintf("tag %s failed readiness; reverted to %s", failedTag, prev),
		ObservedGeneration: inst.Generation,
	})
	if err := a.Status().Update(ctx, inst); err != nil {
		return ctrl.Result{}, err
	}

	if inst.Annotations[hermesv1.AnnotationAutoUpdateTarget] != "" {
		origCR := inst.DeepCopy()
		delete(inst.Annotations, hermesv1.AnnotationAutoUpdateTarget)
		if err := a.Patch(ctx, inst, client.MergeFrom(origCR)); err != nil {
			return ctrl.Result{}, err
		}
	}

	a.Recorder.Eventf(inst, corev1.EventTypeWarning, "AutoUpdateRolledBack",
		"rolled back from %s to %s: %s", failedTag, prev, reason)
	return ctrl.Result{}, nil
}

// rolledBackReason embeds the failed tag in a condition reason. The API server
// accepts only letters, digits, "_", "," and ":" there, so "." and "-" become "_".
func rolledBackReason(failedTag string) string {
	return "RolledBackFrom_" + strings.NewReplacer(".", "_", "-", "_").Replace(failedTag)
}

// removeFailedPods deletes every pod that still runs the tag of the last failed
// rollout. Going back to the previous tag in the StatefulSet is not enough: it
// waits for a broken pod to become ready before it replaces it
// (https://github.com/kubernetes/kubernetes/issues/67250). A rolling update
// starts at the highest ordinal, so the broken pod is not always the first one.
func (a *AutoUpdateReconciler) removeFailedPods(ctx context.Context, inst *hermesv1.HermesInstance) error {
	failed := inst.Status.AutoUpdate.LastFailedTag
	if failed == "" {
		return nil
	}
	sts := &appsv1.StatefulSet{}
	if err := a.Get(ctx, types.NamespacedName{Name: resources.StatefulSetName(inst), Namespace: inst.Namespace}, sts); err != nil {
		return client.IgnoreNotFound(err)
	}
	if sts.Status.ObservedGeneration < sts.Generation || runsTag(sts.Spec.Template.Spec, failed) {
		return nil
	}
	pods := &corev1.PodList{}
	if err := a.List(ctx, pods, client.InNamespace(inst.Namespace), client.MatchingLabels(resources.SelectorLabels(inst))); err != nil {
		return err
	}
	for i := range pods.Items {
		pod := &pods.Items[i]
		if !pod.DeletionTimestamp.IsZero() || !metav1.IsControlledBy(pod, sts) || !runsTag(pod.Spec, failed) {
			continue
		}
		if err := a.Delete(ctx, pod, client.Preconditions{UID: &pod.UID}); err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			return err
		}
		a.Recorder.Eventf(inst, corev1.EventTypeNormal, "AutoUpdateFailedPodDeleted",
			"deleted pod %s, which still ran the failed tag %s", pod.Name, failed)
	}
	return nil
}

// runsTag reports whether the agent container uses the given image tag.
func runsTag(spec corev1.PodSpec, tag string) bool {
	for _, c := range spec.Containers {
		if c.Name == resources.AgentContainerName {
			return strings.HasSuffix(c.Image, ":"+tag)
		}
	}
	return false
}

// countProbeFailures counts Unhealthy / FailedMount events within the rollout
// window and returns the number for the worst replica. The replicas are not added
// up: several slow starts are not a failed rollout.
func (a *AutoUpdateReconciler) countProbeFailures(ctx context.Context, inst *hermesv1.HermesInstance) (int32, error) {
	list := &corev1.EventList{}
	if err := a.List(ctx, list, client.InNamespace(inst.Namespace)); err != nil {
		return 0, err
	}
	perPod := map[string]int32{}
	var worst int32
	for _, e := range list.Items {
		if e.InvolvedObject.Kind != "Pod" || !isReplicaName(e.InvolvedObject.Name, resources.StatefulSetName(inst)) {
			continue
		}
		if e.Reason != "Unhealthy" && e.Reason != "FailedMount" {
			continue
		}
		if inst.Status.AutoUpdate.RolloutDeadline != nil {
			windowStart := inst.Status.AutoUpdate.RolloutDeadline.Add(-rolloutWindow)
			if e.LastTimestamp.Time.Before(windowStart) {
				continue
			}
		}
		perPod[e.InvolvedObject.Name]++
		worst = max(worst, perPod[e.InvolvedObject.Name])
	}
	return worst, nil
}

// isReplicaName reports whether podName is <statefulSet>-<ordinal>.
func isReplicaName(podName, statefulSet string) bool {
	ordinal, found := strings.CutPrefix(podName, statefulSet+"-")
	if !found {
		return false
	}
	_, err := strconv.ParseUint(ordinal, 10, 31)
	return err == nil
}

func parsePollInterval(s string) (time.Duration, error) {
	if s == "" {
		return time.Hour, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, err
	}
	if d < 15*time.Minute {
		return 15 * time.Minute, nil
	}
	if d > 168*time.Hour {
		return 168 * time.Hour, nil
	}
	return d, nil
}
