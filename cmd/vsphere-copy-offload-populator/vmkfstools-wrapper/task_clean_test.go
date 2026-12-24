package vmkfstoolswrapper

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The clone is a background job in its own process group, as setsid leaves it.
const taskCleanScenario = `
id="test-$$"
task_dir="/tmp/vmkfstools-wrapper-$id"
mkdir -p "$task_dir"
set -m
sleep 60 >/dev/null 2>&1 &
pid=$!
set +m
sleep 2
echo "$pid" > "$task_dir/pid"
sh "$1" --task-clean -i "$id" >/dev/null 2>&1
wait "$pid"
echo "status=$?"
`

func TestTaskCleanStopsRunningClone(t *testing.T) {
	cases := map[string]string{
		"process group": taskCleanScenario,
		// A job without its own group is the launcher before setsid has run.
		"group not created yet": strings.NewReplacer("set -m\n", "", "set +m\n", "").Replace(taskCleanScenario),
	}
	for name, scenario := range cases {
		t.Run(name, func(t *testing.T) { runTaskClean(t, scenario) })
	}
}

func runTaskClean(t *testing.T, scenario string) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available")
	}
	dir := t.TempDir()
	wrapper := filepath.Join(dir, "wrapper.sh")
	if err := os.WriteFile(wrapper, []byte(strings.ReplaceAll(string(Script), "\r\n", "\n")), 0o755); err != nil {
		t.Fatal(err)
	}
	// The wrapper needs bash features, and sh is dash on some distributions.
	for name, body := range map[string]string{"logger": "", "sh": "exec \"" + filepath.ToSlash(bash) + "\" \"$@\"\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	cmd := exec.Command(bash, "-c", scenario, "bash", filepath.ToSlash(wrapper))
	cmd.Env = append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(out)); got == "status=0" {
		t.Fatalf("clone process ran to completion after task clean: %s", got)
	}
}
