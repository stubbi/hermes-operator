package resources

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	hermesv1 "github.com/paperclipinc/hermes-operator/api/v1"
)

// InitialDirsKey is the well-known data key holding the newline-separated list
// of directories to mkdir -p. Stored under a key that cannot collide with any
// EncodeWorkspacePath output (the "__" prefix is reserved).
const InitialDirsKey = "__hermes_initial_dirs__"

const (
	// agentConfigFile is mounted from the config ConfigMap over whatever the
	// agent home has under this name.
	agentConfigFile = "config.yaml"
	// selfConfigPatchKey holds spec.patchConfig of a HermesSelfConfig. It shares
	// the workspace ConfigMap but is not a workspace file.
	selfConfigPatchKey = "selfconfig.yaml"
)

// WorkspaceConfigMapName returns the deterministic name.
func WorkspaceConfigMapName(inst *hermesv1.HermesInstance) string {
	return inst.Name + "-workspace"
}

// EncodeWorkspacePath turns "a/b/c.md" into "a__b__c.md". This is the
// canonical encoding shared with the workspace init container, which decodes it,
// and the HermesSelfConfig SSA writer.
func EncodeWorkspacePath(path string) string {
	return strings.ReplaceAll(path, "/", "__")
}

// DecodeWorkspacePath is the inverse of EncodeWorkspacePath.
func DecodeWorkspacePath(key string) string {
	return strings.ReplaceAll(key, "__", "/")
}

// CheckWorkspacePath returns an error when no file can be seeded at path.
func CheckWorkspacePath(path string) error {
	switch {
	case path == agentConfigFile || path == selfConfigPatchKey:
		return fmt.Errorf("%q is reserved, use spec.config", path)
	case !isBelowHome(path):
		return fmt.Errorf("%.100q is not a relative path below ~/.hermes", path)
	case DecodeWorkspacePath(EncodeWorkspacePath(path)) != path:
		return fmt.Errorf("%.100q cannot be stored: \"__\" stands for \"/\" in the workspace ConfigMap", path)
	}
	return nil
}

// CheckWorkspaceDir returns an error when path cannot be created as a directory.
func CheckWorkspaceDir(path string) error {
	if !isBelowHome(strings.TrimSuffix(path, "/")) {
		return fmt.Errorf("%.100q is not a relative path below ~/.hermes", path)
	}
	return nil
}

func isBelowHome(path string) bool {
	return !slices.ContainsFunc(strings.Split(path, "/"), func(segment string) bool {
		return segment == "" || segment == "." || segment == ".."
	})
}

// BuildWorkspaceConfigMap creates the ConfigMap holding spec.workspace.initialFiles
// (path-encoded into ConfigMap data keys) and spec.workspace.initialDirs (under
// a single newline-separated key). referenced is the data of
// spec.workspace.configMapRef: its keys are encoded the same way, and
// initialFiles win over it.
//
// A path that cannot be seeded is left out. The webhook warns about it.
func BuildWorkspaceConfigMap(inst *hermesv1.HermesInstance, referenced map[string]string) *corev1.ConfigMap {
	data := map[string]string{}
	for key, content := range referenced {
		if key != InitialDirsKey && key != agentConfigFile && key != selfConfigPatchKey {
			data[key] = content
		}
	}
	for _, f := range inst.Spec.Workspace.InitialFiles {
		if CheckWorkspacePath(f.Path) == nil {
			data[EncodeWorkspacePath(f.Path)] = f.Content
		}
	}
	var dirs []string
	for _, dir := range inst.Spec.Workspace.InitialDirs {
		if CheckWorkspaceDir(dir) == nil {
			dirs = append(dirs, strings.TrimSuffix(dir, "/"))
		}
	}
	if len(dirs) > 0 {
		sort.Strings(dirs)
		data[InitialDirsKey] = strings.Join(dirs, "\n") + "\n"
	}
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      WorkspaceConfigMapName(inst),
			Namespace: inst.Namespace,
			Labels:    LabelsForInstance(inst),
		},
		Data: data,
	}
}
