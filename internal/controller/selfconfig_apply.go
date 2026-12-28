/*
Copyright 2026 Paperclip.inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package controller

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/structured-merge-diff/v6/fieldpath"

	hermesv1 "github.com/paperclipinc/hermes-operator/api/v1"
	"github.com/paperclipinc/hermes-operator/internal/resources"
)

// SelfConfigFieldManager is the SSA field manager string the operator uses
// when applying HermesSelfConfig-driven mutations to HermesInstance and to
// the workspace ConfigMap. Any other manager that writes the same path
// produces an SSA conflict, which is exactly what we want: GitOps tools
// keep their fields, this manager keeps its own.
const SelfConfigFieldManager = "hermes.agent/selfconfig"

// ForceOwnershipAnnotation, when set to "true" on a HermesSelfConfig,
// causes the reconciler to call client.Apply with client.ForceOwnership.
// Default behaviour (no annotation, or "false") is collaborative: SSA
// conflicts are surfaced as a Denied status and reported via an Event.
const ForceOwnershipAnnotation = "hermes.agent/force-ownership"

// newPartialInstance returns a HermesInstance carrying only the apiVersion +
// kind + identity fields. Callers populate exactly the spec fields they
// intend to own. SSA semantics: an empty/zero field is NOT claimed.
func newPartialInstance(parent *hermesv1.HermesInstance) *hermesv1.HermesInstance {
	return &hermesv1.HermesInstance{
		TypeMeta: metav1.TypeMeta{
			APIVersion: hermesv1.GroupVersion.String(),
			Kind:       "HermesInstance",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      parent.Name,
			Namespace: parent.Namespace,
		},
	}
}

// buildSkillsPatch returns a partial HermesInstance whose .spec.skills holds
// only the entries from sc.Spec.AddSkills. SSA merges these into the existing
// slice by listMapKey=source.
func buildSkillsPatch(parent *hermesv1.HermesInstance, sc *hermesv1.HermesSelfConfig) *hermesv1.HermesInstance {
	p := newPartialInstance(parent)
	for _, s := range sc.Spec.AddSkills {
		p.Spec.Skills = append(p.Spec.Skills, hermesv1.InstanceSkill(s))
	}
	return p
}

// buildEnvVarsPatch returns a partial HermesInstance whose .spec.env holds
// only the entries from sc.Spec.AddEnvVars. SSA merges by listMapKey=name.
func buildEnvVarsPatch(parent *hermesv1.HermesInstance, sc *hermesv1.HermesSelfConfig) *hermesv1.HermesInstance {
	p := newPartialInstance(parent)
	for _, ev := range sc.Spec.AddEnvVars {
		out := corev1.EnvVar{Name: ev.Name, Value: ev.Value}
		if ev.ValueFrom != nil {
			out.Value = ""
			vf := &corev1.EnvVarSource{}
			if ev.ValueFrom.SecretKeyRef != nil {
				vf.SecretKeyRef = &corev1.SecretKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{Name: ev.ValueFrom.SecretKeyRef.Name},
					Key:                  ev.ValueFrom.SecretKeyRef.Key,
				}
			}
			if ev.ValueFrom.ConfigMapKeyRef != nil {
				vf.ConfigMapKeyRef = &corev1.ConfigMapKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{Name: ev.ValueFrom.ConfigMapKeyRef.Name},
					Key:                  ev.ValueFrom.ConfigMapKeyRef.Key,
				}
			}
			out.ValueFrom = vf
		}
		p.Spec.Env = append(p.Spec.Env, out)
	}
	return p
}

// buildParentPatch returns everything the request adds to the parent in one
// partial HermesInstance, together with the skills and variables this field
// manager still owns from earlier requests. Without those, SSA would remove
// them. The resourceVersion makes the apply fail if the parent, and with it the
// ownership read here, has changed in the meantime.
func buildParentPatch(parent *hermesv1.HermesInstance, sc *hermesv1.HermesSelfConfig) (*hermesv1.HermesInstance, error) {
	p := buildSkillsPatch(parent, sc)
	p.Spec.Env = buildEnvVarsPatch(parent, sc).Spec.Env
	p.ResourceVersion = parent.ResourceVersion

	owned, err := selfConfigFields(parent)
	if err != nil {
		return nil, err
	}

	for _, s := range parent.Spec.Skills {
		requested := slices.ContainsFunc(p.Spec.Skills, func(have hermesv1.InstanceSkill) bool { return have.Source == s.Source })
		entry := fieldpath.MakePathOrDie("spec", "skills", fieldpath.KeyByFields("source", s.Source))
		if requested || !owned.Has(entry) {
			continue
		}
		// Another manager may have taken over a value. Do not claim it back.
		if !owned.Has(append(entry.Copy(), fieldpath.MakePathOrDie("version")...)) {
			s.Version = ""
		}
		p.Spec.Skills = append(p.Spec.Skills, s)
	}
	for _, ev := range parent.Spec.Env {
		requested := slices.ContainsFunc(p.Spec.Env, func(have corev1.EnvVar) bool { return have.Name == ev.Name })
		entry := fieldpath.MakePathOrDie("spec", "env", fieldpath.KeyByFields("name", ev.Name))
		if requested || !owned.Has(entry) {
			continue
		}
		if !owned.Has(append(entry.Copy(), fieldpath.MakePathOrDie("value")...)) {
			ev.Value = ""
		}
		if !ownsBelow(owned, append(entry.Copy(), fieldpath.MakePathOrDie("valueFrom")...)) {
			ev.ValueFrom = nil
		}
		p.Spec.Env = append(p.Spec.Env, ev)
	}
	return p, nil
}

// selfConfigFields returns the fields of obj that earlier HermesSelfConfig
// requests have applied.
func selfConfigFields(obj metav1.Object) (*fieldpath.Set, error) {
	owned := &fieldpath.Set{}
	for _, mf := range obj.GetManagedFields() {
		if mf.Manager != SelfConfigFieldManager || mf.Operation != metav1.ManagedFieldsOperationApply || mf.FieldsV1 == nil {
			continue
		}
		set := &fieldpath.Set{}
		if err := set.FromJSON(bytes.NewReader(mf.FieldsV1.Raw)); err != nil {
			return nil, fmt.Errorf("read managed fields of %s: %w", mf.Manager, err)
		}
		owned = owned.Union(set)
	}
	return owned, nil
}

// keepSelfConfigKeys adds to desired what earlier HermesSelfConfig requests have
// written into the current ConfigMap. Keys that desired already has win.
func keepSelfConfigKeys(desired, current *corev1.ConfigMap) error {
	owned, err := selfConfigFields(current)
	if err != nil {
		return err
	}
	for key, value := range current.Data {
		if _, set := desired.Data[key]; !set && owned.Has(fieldpath.MakePathOrDie("data", key)) {
			desired.Data[key] = value
		}
	}
	return nil
}

// ownsBelow reports whether the set has the path or anything under it.
func ownsBelow(set *fieldpath.Set, path fieldpath.Path) bool {
	if set.Has(path) {
		return true
	}
	for _, element := range path {
		set = set.WithPrefix(element)
	}
	return !set.Empty()
}

// isTransient reports whether the same request can succeed on a later try: the
// parent changed since it was read, or the API server or a webhook could not be
// reached, as happens right after an operator restart. A field-manager conflict,
// a validation error and a refusal by a webhook are final.
func isTransient(err error) bool {
	if apierrors.HasStatusCause(err, metav1.CauseTypeFieldManagerConflict) {
		return false
	}
	var status apierrors.APIStatus
	if errors.As(err, &status) {
		code := status.Status().Code
		return code == http.StatusConflict || code == http.StatusTooManyRequests || code >= http.StatusInternalServerError
	}
	var network net.Error
	return errors.As(err, &network)
}

func formatAppliedFieldEnv(name string) string { return fmt.Sprintf("spec.env[name=%s]", name) }
func formatAppliedFieldSkill(source string) string {
	return fmt.Sprintf("spec.skills[source=%s]", source)
}
func formatAppliedFieldFile(path string) string {
	return fmt.Sprintf("workspace-configmap.data[path=%s]", path)
}

// buildWorkspaceFilesPatch returns a partial workspace ConfigMap whose Data
// holds only the keys we want to claim ownership of via SSA. Nested paths
// are encoded with "/" -> "__" (openclaw lesson #482). The reconciler will
// SSA-apply this against the existing workspace ConfigMap created by the
// HermesInstance reconciler; SSA's "atomic for map values" semantics mean
// non-listed keys remain owned by whoever wrote them.
func buildWorkspaceFilesPatch(parent *hermesv1.HermesInstance, sc *hermesv1.HermesSelfConfig) *corev1.ConfigMap {
	cm := &corev1.ConfigMap{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      resources.WorkspaceConfigMapName(parent),
			Namespace: parent.Namespace,
		},
		Data: map[string]string{},
	}
	for _, f := range sc.Spec.AddWorkspaceFiles {
		cm.Data[resources.EncodeWorkspacePath(f.Path)] = f.Content
	}
	return cm
}

// buildPatchConfigPayload turns a patchConfig into a partial workspace
// ConfigMap with key "selfconfig.yaml". The hermes-agent runtime merges
// this on top of ~/.hermes/config.yaml at startup. JSON is valid YAML, so
// we store the patch verbatim: the agent normalises at load time.
func buildPatchConfigPayload(parent *hermesv1.HermesInstance, sc *hermesv1.HermesSelfConfig) *corev1.ConfigMap {
	cm := &corev1.ConfigMap{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      resources.WorkspaceConfigMapName(parent),
			Namespace: parent.Namespace,
		},
		Data: map[string]string{},
	}
	if sc.Spec.PatchConfig == nil || len(sc.Spec.PatchConfig.Raw) == 0 {
		return cm
	}
	cm.Data["selfconfig.yaml"] = string(sc.Spec.PatchConfig.Raw)
	return cm
}

// buildProfileSnapshotPayload returns the Job that materialises a Honcho
// profile snapshot. Unlike the HermesInstance / ConfigMap payloads, Jobs are
// NOT SSA-patched: they are created with a deterministic name; the apiserver
// either creates a new Job or no-ops on AlreadyExists.
func buildProfileSnapshotPayload(parent *hermesv1.HermesInstance, sc *hermesv1.HermesSelfConfig, when time.Time) *batchv1.Job {
	if sc.Spec.AddProfileSnapshot == nil {
		return nil
	}
	return resources.BuildSnapshotJob(parent, sc.Spec.AddProfileSnapshot.ProfileID, sc.Spec.AddProfileSnapshot.Data, when)
}

// mergeConfigMapPatches combines two partial ConfigMaps of the same name into
// one. Keys from `right` win on collision (last-write semantics on equal-shape
// partials produced by this controller).
func mergeConfigMapPatches(left, right *corev1.ConfigMap) *corev1.ConfigMap {
	if left == nil {
		return right
	}
	if right == nil {
		return left
	}
	out := left.DeepCopy()
	if out.Data == nil {
		out.Data = map[string]string{}
	}
	for k, v := range right.Data {
		out.Data[k] = v
	}
	return out
}
