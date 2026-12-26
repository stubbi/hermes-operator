package depfloor

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// Floors that keep the scanned standard library and golang.org/x/net free of
// the advisories reported by govulncheck (GO-2026-7051, GO-2026-7052).
const (
	minGoDirective = "1.26.12"
	minXNet        = "v0.64.0"
)

// floorByLine maps each supported Go release line to its minimum patch
// release. Every Go pin in the Dockerfile and CI workflows must meet the floor
// of its line, so a revert of any pin fails this test.
var floorByLine = map[string]string{
	"1.26": "1.26.12",
	"1.27": "1.27.5",
}

var (
	goDirectiveRe = regexp.MustCompile(`(?m)^go\s+(\S+)$`)
	xnetRe        = regexp.MustCompile(`(?m)^\s*golang\.org/x/net\s+(v\S+)`)
	dockerGoRe    = regexp.MustCompile(`golang:(\d+\.\d+(?:\.\d+)?)`)
	goVersionRe   = regexp.MustCompile(`go-version:\s*["']?(\d+\.\d+(?:\.\d+)?)`)
	matrixGoRe    = regexp.MustCompile(`(?m)^\s*go:\s*\[([^\]]*)\]`)
	versionRe     = regexp.MustCompile(`\d+\.\d+(?:\.\d+)?`)
)

func parseVersion(t *testing.T, v string) [3]int {
	t.Helper()
	v = strings.TrimPrefix(v, "v")
	parts := strings.SplitN(v, ".", 3)
	var out [3]int
	for i := 0; i < 3 && i < len(parts); i++ {
		n, err := strconv.Atoi(parts[i])
		if err != nil {
			t.Fatalf("cannot parse version %q: %v", v, err)
		}
		out[i] = n
	}
	return out
}

func atLeast(a, b [3]int) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] > b[i]
		}
	}
	return true
}

// checkGoPin reports an error when a Go version pin in the named file is below
// the floor of its release line.
func checkGoPin(t *testing.T, file, version string) {
	t.Helper()
	line := version
	if parts := strings.SplitN(version, ".", 3); len(parts) >= 2 {
		line = parts[0] + "." + parts[1]
	}
	floor, ok := floorByLine[line]
	if !ok {
		t.Errorf("%s pins Go %s, which is not a supported release line", file, version)
		return
	}
	if !atLeast(parseVersion(t, version), parseVersion(t, floor)) {
		t.Errorf("%s pins Go %s, below the required floor %s", file, version, floor)
	}
}

func TestGoModFloors(t *testing.T) {
	data, err := os.ReadFile("../../go.mod")
	if err != nil {
		t.Fatal(err)
	}
	mod := string(data)

	m := goDirectiveRe.FindStringSubmatch(mod)
	if m == nil {
		t.Fatal("go.mod has no go directive")
	}
	if !atLeast(parseVersion(t, m[1]), parseVersion(t, minGoDirective)) {
		t.Errorf("go directive %s is below the required floor %s", m[1], minGoDirective)
	}

	x := xnetRe.FindStringSubmatch(mod)
	if x == nil {
		t.Fatal("go.mod does not require golang.org/x/net")
	}
	if !atLeast(parseVersion(t, x[1]), parseVersion(t, minXNet)) {
		t.Errorf("golang.org/x/net %s is below the required floor %s", x[1], minXNet)
	}
}

func TestGoPinFloors(t *testing.T) {
	dockerfile, err := os.ReadFile("../../Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	dockerMatches := dockerGoRe.FindAllStringSubmatch(string(dockerfile), -1)
	if len(dockerMatches) == 0 {
		t.Fatal("Dockerfile has no golang base image pin")
	}
	for _, m := range dockerMatches {
		checkGoPin(t, "Dockerfile", m[1])
	}

	workflows, err := filepath.Glob("../../.github/workflows/*.y*ml")
	if err != nil {
		t.Fatal(err)
	}
	if len(workflows) == 0 {
		t.Fatal("no workflow files found")
	}
	for _, wf := range workflows {
		data, err := os.ReadFile(wf)
		if err != nil {
			t.Fatal(err)
		}
		name := filepath.Base(wf)
		text := string(data)
		for _, m := range goVersionRe.FindAllStringSubmatch(text, -1) {
			checkGoPin(t, name, m[1])
		}
		for _, m := range matrixGoRe.FindAllStringSubmatch(text, -1) {
			for _, v := range versionRe.FindAllString(m[1], -1) {
				checkGoPin(t, name, v)
			}
		}
	}
}
