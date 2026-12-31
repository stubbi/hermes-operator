package resources

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/intstr"

	hermesv1 "github.com/paperclipinc/hermes-operator/api/v1"
)

func TestBuildPDB_DefaultMaxUnavailable(t *testing.T) {
	t.Parallel()
	inst := &hermesv1.HermesInstance{
		ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "agents"},
	}
	pdb := BuildPDB(inst)
	assert.Equal(t, "demo", pdb.Name)
	assert.Equal(t, "agents", pdb.Namespace)
	assert.NotNil(t, pdb.Spec.MaxUnavailable)
	assert.Equal(t, intstr.FromInt(1), *pdb.Spec.MaxUnavailable)
	assert.Equal(t, "demo", pdb.Spec.Selector.MatchLabels["app.kubernetes.io/instance"])
}

func TestBuildPDB_HonorsMinAvailable(t *testing.T) {
	t.Parallel()
	pdbMin := intstr.FromString("50%")
	inst := &hermesv1.HermesInstance{
		ObjectMeta: metav1.ObjectMeta{Name: "demo"},
		Spec: hermesv1.HermesInstanceSpec{
			Availability: hermesv1.AvailabilitySpec{
				PodDisruptionBudget: hermesv1.PDBSpec{Enabled: Ptr(true), MinAvailable: &pdbMin},
			},
		},
	}
	pdb := BuildPDB(inst)
	assert.NotNil(t, pdb.Spec.MinAvailable)
	assert.Equal(t, "50%", pdb.Spec.MinAvailable.StrVal)
	assert.Nil(t, pdb.Spec.MaxUnavailable, "MinAvailable and MaxUnavailable are mutually exclusive")
}

func TestBuildPDB_SelectsOnlyTheAgentPod(t *testing.T) {
	t.Parallel()
	inst := &hermesv1.HermesInstance{
		ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "agents"},
		Spec: hermesv1.HermesInstanceSpec{
			Backup: hermesv1.BackupSpec{
				S3: &hermesv1.BackupS3Spec{Bucket: "backups", Endpoint: "s3.example.com"},
			},
		},
	}
	selector, err := metav1.LabelSelectorAsSelector(BuildPDB(inst).Spec.Selector)
	require.NoError(t, err)

	agent := BuildStatefulSet(inst, nil).Spec.Template.Labels
	assert.True(t, selector.Matches(labels.Set(agent)), "the agent pod must stay protected")

	jobPods := map[string]map[string]string{
		"one-shot backup":  BuildBackupOneShotJob(inst, BackupJobOpts{Name: "demo-backup-final", Kind: "onDelete"}).Spec.Template.Labels,
		"scheduled backup": BuildBackupCronJob(inst).Spec.JobTemplate.Spec.Template.Labels,
		"prune":            BuildBackupPruneCronJob(inst).Spec.JobTemplate.Spec.Template.Labels,
		"snapshot":         BuildSnapshotJob(inst, "user-42", "{}", time.Now()).Spec.Template.Labels,
	}
	for name, template := range jobPods {
		// The Job controller adds this label to every pod it creates.
		pod := labels.Merge(template, labels.Set{batchv1.JobNameLabel: "some-job"})
		assert.False(t, selector.Matches(pod), "%s pod must not be selected", name)
	}
}

func TestPDBName(t *testing.T) {
	t.Parallel()
	inst := &hermesv1.HermesInstance{ObjectMeta: metav1.ObjectMeta{Name: "demo"}}
	assert.Equal(t, "demo", PDBName(inst))
}
