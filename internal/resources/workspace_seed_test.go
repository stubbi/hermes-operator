package resources

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"

	hermesv1 "github.com/paperclipinc/hermes-operator/api/v1"
)

// seedVolume lays files out like a mounted ConfigMap: every key is a symbolic
// link into a hidden directory.
func seedVolume(t *testing.T, data map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(dir, "..data"), 0o755))
	for key, content := range data {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "..data", key), []byte(content), 0o644))
		require.NoError(t, os.Symlink(filepath.Join("..data", key), filepath.Join(dir, key)))
	}
	return dir
}

func runWorkspaceSeed(t *testing.T, seed, home string) string {
	t.Helper()
	out, err := exec.Command("/bin/sh", "-c", workspaceSeedScript, "init-workspace", seed, home).CombinedOutput()
	require.NoError(t, err, "a path that cannot be seeded must not keep the agent from starting: %s", out)
	return string(out)
}

// tree returns every file below dir with its content. Directories end in "/",
// and a symbolic link shows its target.
func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	got := map[string]string{}
	require.NoError(t, filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == dir {
			return err
		}
		name := strings.TrimPrefix(path, dir+"/")
		switch {
		case d.IsDir():
			got[name+"/"] = ""
		case d.Type()&fs.ModeSymlink != 0:
			target, err := os.Readlink(path)
			got[name] = "-> " + target
			return err
		default:
			content, err := os.ReadFile(path)
			got[name] = string(content)
			return err
		}
		return nil
	}))
	return got
}

func TestWorkspaceSeedScript_FreshThenReusedVolume(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	inst := minimalInstance()
	inst.Spec.Workspace = hermesv1.WorkspaceSpec{
		InitialFiles: []hermesv1.WorkspaceFile{
			{Path: "SOUL.md", Content: "seeded soul\n"},
			{Path: "notes/finance/2026.md", Content: "seeded note"},
			{Path: ".hidden", Content: "dot"},
			{Path: "empty", Content: ""},
		},
		InitialDirs: []string{"projects/demo", "notes/"},
	}
	want := map[string]string{
		"SOUL.md": "seeded soul\n", ".hidden": "dot", "empty": "",
		"notes/": "", "notes/finance/": "", "notes/finance/2026.md": "seeded note",
		"projects/": "", "projects/demo/": "",
	}
	runWorkspaceSeed(t, seedVolume(t, BuildWorkspaceConfigMap(inst, nil).Data), home)
	assert.Equal(t, want, tree(t, home), "fresh volume")

	require.NoError(t, os.WriteFile(filepath.Join(home, "SOUL.md"), []byte("changed by the agent"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(home, "notes/own.md"), []byte("written by the agent"), 0o644))
	want["SOUL.md"], want["notes/own.md"] = "changed by the agent", "written by the agent"
	inst.Spec.Workspace.InitialFiles[1].Content = "another note"
	inst.Spec.Workspace.InitialFiles = append(inst.Spec.Workspace.InitialFiles, hermesv1.WorkspaceFile{Path: "notes/new.md", Content: "new"})
	want["notes/new.md"] = "new"

	out := runWorkspaceSeed(t, seedVolume(t, BuildWorkspaceConfigMap(inst, nil).Data), home)
	assert.Equal(t, want, tree(t, home), "reused volume")
	assert.Equal(t, "added notes/new.md\n", out)
}

func TestWorkspaceSeedScript_StaysInsideTheHome(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	home, outside := filepath.Join(parent, "home"), filepath.Join(parent, "outside")
	require.NoError(t, os.Mkdir(home, 0o755))
	require.NoError(t, os.Mkdir(outside, 0o755))
	// What an agent could have left behind.
	require.NoError(t, os.Symlink("../outside", filepath.Join(home, "link")))
	require.NoError(t, os.Symlink("../outside/target", filepath.Join(home, "dangling")))
	require.NoError(t, os.WriteFile(filepath.Join(home, "file"), []byte("not a directory"), 0o644))

	out := runWorkspaceSeed(t, seedVolume(t, map[string]string{
		"a__..__..__outside__x": "traversal",
		"__outside__x":          "absolute",
		"pkg____init__.py":      "empty segment",
		"link__x":               "linked parent",
		"link__deep__x":         "linked grandparent",
		"dangling":              "linked target",
		"file__x":               "parent is a file",
		"selfconfig.yaml":       "not a workspace file",
		"config.yaml":           "mounted from elsewhere",
		"good.md":               "good",
		InitialDirsKey:          "../outside/d\n/outside/d\nlink/d\nfile/d\n.\n\ngood\n",
	}), home)

	assert.Empty(t, tree(t, outside), "nothing may be written outside the home:\n%s", out)
	assert.Equal(t, map[string]string{
		"link": "-> ../outside", "dangling": "-> ../outside/target", "file": "not a directory",
		"good.md": "good", "good/": "",
	}, tree(t, home), out)
	for _, path := range []string{"a__..__..__outside__x", "__outside__x", "pkg____init__.py", "link/x", "link/deep/x", "file/x", "../outside/d", "/outside/d", "link/d", "file/d"} {
		assert.Contains(t, out, "skipped "+path+":")
	}
}

func TestBuildStatefulSet_WorkspaceSeedOnlyWhenUsed(t *testing.T) {
	t.Parallel()
	selfConfigure := func(enabled bool, actions ...hermesv1.SelfConfigAction) hermesv1.HermesInstanceSpec {
		return hermesv1.HermesInstanceSpec{SelfConfigure: hermesv1.SelfConfigureSpec{Enabled: Ptr(enabled), AllowedActions: actions}}
	}
	workspace := func(ws hermesv1.WorkspaceSpec) hermesv1.HermesInstanceSpec {
		return hermesv1.HermesInstanceSpec{Workspace: ws}
	}
	for name, tc := range map[string]struct {
		spec hermesv1.HermesInstanceSpec
		want bool
	}{
		"nothing to seed":           {hermesv1.HermesInstanceSpec{}, false},
		"files":                     {workspace(hermesv1.WorkspaceSpec{InitialFiles: []hermesv1.WorkspaceFile{{Path: "a"}}}), true},
		"directories":               {workspace(hermesv1.WorkspaceSpec{InitialDirs: []string{"a"}}), true},
		"referenced ConfigMap":      {workspace(hermesv1.WorkspaceSpec{ConfigMapRef: &corev1.LocalObjectReference{Name: "a"}}), true},
		"self-config with files":    {selfConfigure(true, hermesv1.ActionWorkspaceFiles), true},
		"self-config without files": {selfConfigure(true, hermesv1.ActionSkills), false},
		"self-config disabled":      {selfConfigure(false, hermesv1.ActionWorkspaceFiles), false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inst := minimalInstance()
			inst.Spec.Workspace, inst.Spec.SelfConfigure = tc.spec.Workspace, tc.spec.SelfConfigure
			inst.Spec.InitContainers = []corev1.Container{{Name: "user-init"}}
			var names []string
			for _, c := range BuildStatefulSet(inst, []corev1.Container{{Name: "init-restore"}}).Spec.Template.Spec.InitContainers {
				names = append(names, c.Name)
			}
			want := []string{"init-restore", "user-init"}
			if tc.want {
				want = []string{"init-restore", "init-workspace", "user-init"}
			}
			assert.Equal(t, want, names, "the seed must not overwrite what a restore brings back")
		})
	}
}

func TestBuildStatefulSet_WorkspaceSeedContainer(t *testing.T) {
	t.Parallel()
	inst := minimalInstance()
	inst.Spec.Workspace.InitialDirs = []string{"a"}
	seed := func() corev1.Container { return BuildStatefulSet(inst, nil).Spec.Template.Spec.InitContainers[0] }

	agent := BuildStatefulSet(inst, nil).Spec.Template.Spec.Containers[0]
	c := seed()
	assert.Equal(t, agent.Image, c.Image)
	assert.Equal(t, agent.ImagePullPolicy, c.ImagePullPolicy)
	assert.Equal(t, agent.Resources, c.Resources, "the QoS class of the pod must not change")
	assert.Equal(t, int64(1000), *c.SecurityContext.RunAsUser)
	assert.Equal(t, int64(1000), *c.SecurityContext.RunAsGroup)
	assert.True(t, *c.SecurityContext.ReadOnlyRootFilesystem)
	assert.False(t, *c.SecurityContext.AllowPrivilegeEscalation)
	assert.Equal(t, []corev1.Capability{"ALL"}, c.SecurityContext.Capabilities.Drop)

	inst.Spec.Security.PodSecurityContext = &corev1.PodSecurityContext{FSGroup: Ptr(int64(3000))}
	assert.Equal(t, int64(1000), *seed().SecurityContext.RunAsUser, "no user in the override")
	inst.Spec.Security.PodSecurityContext.RunAsUser = Ptr(int64(2000))
	assert.Equal(t, int64(2000), *seed().SecurityContext.RunAsUser)
	assert.Nil(t, seed().SecurityContext.RunAsGroup, "the group comes from the pod")
	inst.Spec.Security.ContainerSecurityContext = &corev1.SecurityContext{RunAsUser: Ptr(int64(2001)), RunAsGroup: Ptr(int64(2002))}
	assert.Equal(t, int64(2001), *seed().SecurityContext.RunAsUser)
	assert.Equal(t, int64(2002), *seed().SecurityContext.RunAsGroup)
}
