/*
Copyright 2026 Paperclip.inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Package controller contains envtest-based tests for the autoupdate sub-controller.
//
// envtest runs no StatefulSet controller and no kubelet, so the specs write the
// StatefulSet status themselves where a rollout has to advance.
package controller

import (
	"context"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	hermesv1 "github.com/paperclipinc/hermes-operator/api/v1"
)

var _ = Describe("AutoUpdate sub-controller", func() {
	const (
		auName    = "demo-autoupdate"
		namespace = "default"
		timeout   = 30 * time.Second
		interval  = 250 * time.Millisecond
	)

	ctx := context.Background()

	newAutoUpdateInstance := func(enabled bool, currentTag string) *hermesv1.HermesInstance {
		pollInterval := "15m"
		return &hermesv1.HermesInstance{
			ObjectMeta: metav1.ObjectMeta{
				Name:      auName,
				Namespace: namespace,
			},
			Spec: hermesv1.HermesInstanceSpec{
				Image: hermesv1.ImageSpec{
					Repository: "ghcr.io/stubbi/hermes-agent",
					Tag:        currentTag,
				},
				AutoUpdate: hermesv1.AutoUpdateSpec{
					Enabled:      enabled,
					PollInterval: pollInterval,
					Source: hermesv1.AutoUpdateSourceSpec{
						Registry: "ghcr.io/stubbi/hermes-agent",
					},
				},
			},
		}
	}

	AfterEach(func() {
		// Reset fakeOCI tags to initial state
		fakeOCI.SetTags("ghcr.io/stubbi/hermes-agent", []string{"1.0.0", "1.0.1", "1.1.0"})

		inst := &hermesv1.HermesInstance{}
		if err := k8sClient.Get(ctx, types.NamespacedName{Name: auName, Namespace: namespace}, inst); err == nil {
			if len(inst.Finalizers) > 0 {
				original := inst.DeepCopy()
				inst.Finalizers = nil
				_ = k8sClient.Patch(ctx, inst, client.MergeFrom(original))
			}
			_ = k8sClient.Delete(ctx, inst)
		}
		Eventually(func() error {
			return k8sClient.Get(ctx, types.NamespacedName{Name: auName, Namespace: namespace}, inst)
		}, timeout, interval).Should(Satisfy(apierrors.IsNotFound))
	})

	Context("Idle when not enabled", func() {
		It("does not set targetTag when autoUpdate.enabled=false", func() {
			// Set fake registry to have a much newer tag
			fakeOCI.SetTags("ghcr.io/stubbi/hermes-agent", []string{"1.0.0", "2.0.0", "3.0.0"})

			inst := newAutoUpdateInstance(false, "1.0.0")
			Expect(k8sClient.Create(ctx, inst)).To(Succeed())

			// Wait for STS to be created (controller has reconciled at least once)
			sts := &appsv1.StatefulSet{}
			Eventually(func() error {
				return k8sClient.Get(ctx, types.NamespacedName{Name: auName, Namespace: namespace}, sts)
			}, timeout, interval).Should(Succeed())

			// Give controller time to run a few reconcile cycles
			time.Sleep(2 * time.Second)

			// Verify targetTag is NOT set (controller is idle)
			fresh := &hermesv1.HermesInstance{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: auName, Namespace: namespace}, fresh)).To(Succeed())
			Expect(fresh.Status.AutoUpdate.TargetTag).To(BeEmpty(),
				"autoUpdate.enabled=false must not set targetTag")
		})
	})

	Context("Roll forward when newer tag available", func() {
		It("sets status.autoUpdate.targetTag when fake registry returns a higher tag", func() {
			// Current tag is 1.0.0, registry has 1.1.0
			fakeOCI.SetTags("ghcr.io/stubbi/hermes-agent", []string{"1.0.0", "1.1.0"})

			inst := newAutoUpdateInstance(true, "1.0.0")
			// Use a short poll interval so the controller checks quickly
			inst.Spec.AutoUpdate.PollInterval = "15m"
			// Disable backup-before-update to skip that flow
			disableBackup := false
			inst.Spec.AutoUpdate.BackupBeforeUpdate = &disableBackup
			Expect(k8sClient.Create(ctx, inst)).To(Succeed())

			// Wait for STS to be created
			sts := &appsv1.StatefulSet{}
			Eventually(func() error {
				return k8sClient.Get(ctx, types.NamespacedName{Name: auName, Namespace: namespace}, sts)
			}, timeout, interval).Should(Succeed())

			// The controller should start a rollout because 1.1.0 > 1.0.0
			// Observable side-effects: targetTag is set OR STS image is patched to 1.1.0
			Eventually(func() bool {
				fresh := &hermesv1.HermesInstance{}
				if err := k8sClient.Get(ctx, types.NamespacedName{Name: auName, Namespace: namespace}, fresh); err != nil {
					return false
				}
				if fresh.Status.AutoUpdate.TargetTag == "1.1.0" {
					return true
				}
				// Also accept if STS image was already patched
				if err := k8sClient.Get(ctx, types.NamespacedName{Name: auName, Namespace: namespace}, sts); err != nil {
					return false
				}
				if len(sts.Spec.Template.Spec.Containers) > 0 {
					return sts.Spec.Template.Spec.Containers[0].Image == "ghcr.io/stubbi/hermes-agent:1.1.0"
				}
				return false
			}, timeout, interval).Should(BeTrue(),
				"controller should start rollout to 1.1.0 when enabled and registry has newer tag")
		})
	})

	Context("Rollout to a newer tag", func() {
		const (
			oldImage = "ghcr.io/stubbi/hermes-agent:1.0.0"
			newImage = "ghcr.io/stubbi/hermes-agent:1.1.0"
		)
		key := types.NamespacedName{Name: auName, Namespace: namespace}

		image := func() string {
			sts := &appsv1.StatefulSet{}
			if err := k8sClient.Get(ctx, key, sts); err != nil {
				return err.Error()
			}
			return sts.Spec.Template.Spec.Containers[0].Image
		}
		status := func() hermesv1.AutoUpdateStatus {
			inst := &hermesv1.HermesInstance{}
			Expect(k8sClient.Get(ctx, key, inst)).To(Succeed())
			return inst.Status.AutoUpdate
		}
		// finishRollout does what the StatefulSet controller does once the pod
		// of the current template is ready.
		finishRollout := func(revision string) {
			GinkgoHelper()
			Eventually(func() error {
				sts := &appsv1.StatefulSet{}
				if err := k8sClient.Get(ctx, key, sts); err != nil {
					return err
				}
				sts.Status = appsv1.StatefulSetStatus{
					ObservedGeneration: sts.Generation, Replicas: 1, ReadyReplicas: 1, UpdatedReplicas: 1,
					CurrentReplicas: 1, CurrentRevision: revision, UpdateRevision: revision,
				}
				return k8sClient.Status().Update(ctx, sts)
			}, timeout, interval).Should(Succeed())
		}
		start := func() {
			GinkgoHelper()
			fakeOCI.SetTags("ghcr.io/stubbi/hermes-agent", []string{"1.0.0"})
			inst := newAutoUpdateInstance(true, "1.0.0")
			inst.Spec.AutoUpdate.Enabled = false
			inst.Spec.AutoUpdate.BackupBeforeUpdate = Ptr(false)
			Expect(k8sClient.Create(ctx, inst)).To(Succeed())
			Eventually(image, timeout, interval).Should(Equal(oldImage))
			finishRollout("old")

			fakeOCI.SetTags("ghcr.io/stubbi/hermes-agent", []string{"1.0.0", "1.1.0"})
			Expect(k8sClient.Get(ctx, key, inst)).To(Succeed())
			patch := client.MergeFrom(inst.DeepCopy())
			inst.Spec.AutoUpdate.Enabled = true
			Expect(k8sClient.Patch(ctx, inst, patch)).To(Succeed())
			Eventually(image, timeout, interval).Should(Equal(newImage))
		}

		It("keeps the new image and confirms it only once it is rolled out", func() {
			start()

			By("not confirming while the StatefulSet status still describes the old pod")
			Consistently(func(g Gomega) {
				g.Expect(image()).To(Equal(newImage))
				g.Expect(status().TargetTag).To(Equal("1.1.0"))
				g.Expect(status().LastSuccessTag).To(BeEmpty())
			}, 2*time.Second, interval).Should(Succeed())

			By("confirming when the new pod is ready")
			finishRollout("new")
			Eventually(func() string { return status().LastSuccessTag }, timeout, interval).Should(Equal("1.1.0"))
			Consistently(image, 2*time.Second, interval).Should(Equal(newImage))
			Expect(status().CurrentTag).To(Equal("1.1.0"))

			By("returning to spec.image.tag when auto-update is switched off")
			inst := &hermesv1.HermesInstance{}
			Expect(k8sClient.Get(ctx, key, inst)).To(Succeed())
			patch := client.MergeFrom(inst.DeepCopy())
			inst.Spec.AutoUpdate.Enabled = false
			Expect(k8sClient.Patch(ctx, inst, patch)).To(Succeed())
			Eventually(image, timeout, interval).Should(Equal(oldImage))
		})

		It("goes back to the previous image when the new one misses its deadline", func() {
			start()

			Eventually(func() error {
				inst := &hermesv1.HermesInstance{}
				if err := k8sClient.Get(ctx, key, inst); err != nil {
					return err
				}
				past := metav1.NewTime(time.Now().Add(-time.Minute))
				inst.Status.AutoUpdate.RolloutDeadline = &past
				return k8sClient.Status().Update(ctx, inst)
			}, timeout, interval).Should(Succeed())

			Eventually(func() string { return status().LastFailedTag }, timeout, interval).Should(Equal("1.1.0"))
			Eventually(image, timeout, interval).Should(Equal(oldImage))
			Consistently(image, 2*time.Second, interval).Should(Equal(oldImage))
			Expect(status().TargetTag).To(BeEmpty())
			Expect(status().LastSuccessTag).To(BeEmpty())
			inst := &hermesv1.HermesInstance{}
			Expect(k8sClient.Get(ctx, key, inst)).To(Succeed())
			rolledBack := meta.FindStatusCondition(inst.Status.Conditions, hermesv1.ConditionAutoUpdateRolledBack)
			Expect(rolledBack).NotTo(BeNil())
			Expect(rolledBack.Reason).To(Equal("RolledBackFrom_1_1_0"))

			By("not trying the failed tag again at the next poll")
			Eventually(func(g Gomega) {
				g.Expect(k8sClient.Get(ctx, key, inst)).To(Succeed())
				inst.Status.AutoUpdate.LastCheckTime = nil
				g.Expect(k8sClient.Status().Update(ctx, inst)).To(Succeed())
			}, timeout, interval).Should(Succeed())
			Eventually(func() string {
				Expect(k8sClient.Get(ctx, key, inst)).To(Succeed())
				return meta.FindStatusCondition(inst.Status.Conditions, hermesv1.ConditionAutoUpdated).Reason
			}, timeout, interval).Should(Equal("SuppressedKnownFailure"))
			Expect(image()).To(Equal(oldImage))
		})
	})
})
