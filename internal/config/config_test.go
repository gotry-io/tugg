package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestRead(t *testing.T) {
	dir := t.TempDir()
	if all, err := Read(dir); err != nil || len(all.Worker) != 0 || all.Coordinator != (Coordinator{}) {
		t.Errorf("without a file: %+v, %v", all, err)
	}
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, FileName), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(`
[worker.nas]
memory = "6GB"
cpus = 3
labels = ["home", "slow"]
disk = "60GB"

[worker."mac.example.com"]
memory = "1.5GB"

[coordinator]
disk = "20GB"
`)
	all, err := Read(dir)
	nas, mac := all.Worker["nas"], all.Worker["mac.example.com"]
	if err != nil || len(all.Worker) != 2 || all.Coordinator.Disk != 20<<30 || nas.Disk != 60<<30 || mac.Disk != 0 || nas.Memory != 6<<30 || nas.CPUs != 3 || !slices.Equal(nas.Labels, []string{"home", "slow"}) ||
		mac.Memory != 3<<29 || mac.CPUs != 0 || mac.Labels != nil {
		t.Errorf("it says %+v, %v", all, err)
	}
	for text, says := range map[string]string{
		"[worker.nas]\nmemory = 6":                       "line 2",
		"[worker.nas]\nmemory = \"6 pounds\"":            `"6 pounds" is not a size`,
		"[worker.nas]\ncpus = 0":                         "nas: cpus has to be 1 at least",
		"[worker.nas]\ncpus = \"all\"":                   "line 2",
		"[worker.nas]\ndisk = \"500MB\"":                 "nas: disk has to be 1GB at least",
		"[coordinator]\ndisk = \"0GB\"":                  `"0GB" is not a size`,
		"[coordinator]\ndisk = \"900MB\"":                "the coordinator: disk has to be 1GB at least",
		"[coordinator]\nmemory = \"1GB\"":                "the key coordinator.memory is not known",
		"[worker.nas]\ncores = 3":                        "the key worker.nas.cores is not known",
		"[worker.nas.example.com]\ncpus = 3":             `[worker."nas.example.com"]`,
		"[workers.nas]\ncpus = 3":                        "the key workers",
		"[worker.nas]\ncpus = 3\n[worker.nas]\ncpus = 2": "line 3",
	} {
		write(text)
		if all, err := Read(dir); err == nil || !strings.Contains(err.Error(), says) || !strings.HasPrefix(err.Error(), filepath.Join(dir, FileName)+": ") {
			t.Errorf("%q says %+v, %v", text, all, err)
		}
	}
}
