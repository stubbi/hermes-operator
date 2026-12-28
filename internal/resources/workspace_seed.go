package resources

import (
	"slices"

	corev1 "k8s.io/api/core/v1"

	hermesv1 "github.com/paperclipinc/hermes-operator/api/v1"
)

const (
	workspaceSeedContainerName = "init-workspace"
	workspaceSeedDir           = "/workspace-seed"
	agentHomeDir               = "/opt/data"
)

// workspaceSeedScript copies the mounted workspace ConfigMap ($1) into the
// agent home ($2). It only adds what is missing, so everything the agent has
// changed stays as it is. A path that cannot be seeded is logged and tried again
// at the next start. It never keeps the agent from starting.
//
// The agent can write to its home, so the script does not trust what it finds
// there: it does not follow symbolic links, and a file appears under its final
// name only when it is complete.
const workspaceSeedScript = `set -u
seed=$1
home=$2

skip() { echo "skipped $1: $2" >&2; }

# A relative path without empty, "." or ".." segments.
is_safe() {
  case "/$1/" in
    *//* | */./* | */../*) return 1 ;;
  esac
}

# Creates $home/$1 level by level.
make_dir() {
  dir=$home
  rest=$1/
  while [ -n "$rest" ]; do
    dir=$dir/${rest%%/*}
    rest=${rest#*/}
    if [ -L "$dir" ]; then
      echo "$dir is a symbolic link" >&2
      return 1
    fi
    [ -d "$dir" ] || mkdir "$dir" || return 1
  done
}

add_dir() {
  if ! is_safe "$1"; then
    skip "$1" "not a path below the agent home"
  elif ! make_dir "$1"; then
    skip "$1" "cannot create the directory"
  fi
}

add_file() {
  path=$(printf '%s' "${1##*/}" | sed 's|__|/|g')
  if ! is_safe "$path"; then
    skip "${1##*/}" "not a path below the agent home"
    return
  fi
  case $path in
    */*)
      if ! make_dir "${path%/*}"; then
        skip "$path" "cannot create its directory"
        return
      fi
      ;;
  esac
  if [ -e "$home/$path" ] || [ -L "$home/$path" ]; then
    return
  fi
  if ! tmp=$(mktemp "$home/.seed.XXXXXX"); then
    skip "$path" "cannot write to the agent home"
  elif cp "$1" "$tmp" && chmod 644 "$tmp" && mv "$tmp" "$home/$path"; then
    echo "added $path"
  else
    rm -f "$tmp"
    skip "$path" "cannot write the file"
  fi
}

if [ -f "$seed/` + InitialDirsKey + `" ]; then
  while IFS= read -r line; do
    add_dir "$line"
  done <"$seed/` + InitialDirsKey + `"
fi
for file in "$seed"/* "$seed"/.[!.]*; do
  case ${file##*/} in
    ` + InitialDirsKey + ` | ` + agentConfigFile + ` | ` + selfConfigPatchKey + `) continue ;;
  esac
  if [ -f "$file" ]; then
    add_file "$file"
  fi
done
exit 0
`

// seedsWorkspace reports whether the instance can have anything to seed.
// Instances without it keep their pod template, and so are not restarted.
func seedsWorkspace(inst *hermesv1.HermesInstance) bool {
	ws := inst.Spec.Workspace
	if len(ws.InitialFiles) > 0 || len(ws.InitialDirs) > 0 || ws.ConfigMapRef != nil {
		return true
	}
	sc := inst.Spec.SelfConfigure
	return BoolValue(sc.Enabled) && slices.Contains(sc.AllowedActions, hermesv1.ActionWorkspaceFiles)
}

// buildWorkspaceSeedContainer returns the init container that puts the workspace
// ConfigMap into the agent home, or nil when there is nothing to seed. It takes
// the image and the resources of the agent container: the same image needs no
// second pull, and the same resources change neither what the pod requests nor
// its QoS class.
func buildWorkspaceSeedContainer(inst *hermesv1.HermesInstance, agent *corev1.Container) *corev1.Container {
	if !seedsWorkspace(inst) {
		return nil
	}

	// The agent runs as this user (see BuildAgentRuntimeEnv), so it owns the files.
	user, group := Ptr(int64(1000)), Ptr(int64(1000))
	if own := inst.Spec.Security.PodSecurityContext; own != nil && own.RunAsUser != nil {
		user, group = own.RunAsUser, own.RunAsGroup
	}
	if own := inst.Spec.Security.ContainerSecurityContext; own != nil && own.RunAsUser != nil {
		user, group = own.RunAsUser, own.RunAsGroup
	}

	return &corev1.Container{
		Name:                     workspaceSeedContainerName,
		Image:                    agent.Image,
		ImagePullPolicy:          agent.ImagePullPolicy,
		Command:                  []string{"/bin/sh"},
		Args:                     []string{"-c", workspaceSeedScript, workspaceSeedContainerName, workspaceSeedDir, agentHomeDir},
		Resources:                *agent.Resources.DeepCopy(),
		TerminationMessagePath:   "/dev/termination-log",
		TerminationMessagePolicy: corev1.TerminationMessageReadFile,
		VolumeMounts: []corev1.VolumeMount{
			{Name: "data", MountPath: agentHomeDir},
			{Name: "workspace", MountPath: workspaceSeedDir, ReadOnly: true},
		},
		SecurityContext: &corev1.SecurityContext{
			RunAsUser:                user,
			RunAsGroup:               group,
			AllowPrivilegeEscalation: Ptr(false),
			ReadOnlyRootFilesystem:   Ptr(true),
			Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
		},
	}
}
