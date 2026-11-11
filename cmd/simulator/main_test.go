package main

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

func runCLI(t *testing.T, args ...string) (code int, out string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code = run(args, &stdout, &stderr)
	return code, stdout.String() + stderr.String()
}

func TestSimulatorCLI_PassingRunExitsZeroAndReportsEachSeed(t *testing.T) {
	code, out := runCLI(t, "-clients", "5", "-ops", "300", "-runs", "3", "-seed", "10", "-chaos")
	if code != 0 {
		t.Fatalf("exit code %d, output:\n%s", code, out)
	}
	for _, want := range []string{"seed=10 ok", "seed=11 ok", "seed=12 ok", "3 run(s), 0 failed"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

func TestSimulatorCLI_ChaosTurnsOnFaultsButExplicitFlagsWin(t *testing.T) {
	_, out := runCLI(t, "-clients", "6", "-ops", "2000", "-chaos", "-restart", "0")
	if !strings.Contains(out, "restarts=0") {
		t.Errorf("-restart 0 should override -chaos:\n%s", out)
	}
	if strings.Contains(out, "disconnects=0 reconnects=0") {
		t.Errorf("-chaos should have produced disconnects:\n%s", out)
	}
}

func TestSimulatorCLI_RejectsBadArguments(t *testing.T) {
	for _, args := range [][]string{{"-clients", "0"}, {"-runs", "0"}, {"-ops", "-1"}, {"-nope"}} {
		if code, _ := runCLI(t, args...); code != 2 {
			t.Errorf("args %v: exit code %d, want 2", args, code)
		}
	}
}

func TestSimulatorCLI_IsDeterministic(t *testing.T) {
	_, a := runCLI(t, "-clients", "4", "-ops", "500", "-seed", "7", "-chaos")
	_, b := runCLI(t, "-clients", "4", "-ops", "500", "-seed", "7", "-chaos")
	strip := func(s string) string { // timings and memory differ between runs, nothing else may
		var keep []string
		for _, line := range strings.Split(s, "\n") {
			if i := strings.Index(line, " in "); i >= 0 {
				if j := strings.Index(line[i:], ": "); j >= 0 {
					line = line[:i] + line[i+j:]
				}
			}
			if !strings.Contains(line, "peak process memory") {
				keep = append(keep, line)
			}
		}
		return strings.Join(keep, "\n")
	}
	if strip(a) != strip(b) {
		t.Errorf("same seed, different output:\n%s\n---\n%s", a, b)
	}
}

func TestSimulatorCLI_WritesProfiles(t *testing.T) {
	dir := t.TempDir()
	cpu, mem := dir+"/cpu.pprof", dir+"/mem.pprof"
	code, out := runCLI(t, "-clients", "4", "-ops", "2000", "-cpuprofile", cpu, "-memprofile", mem)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	for _, path := range []string{cpu, mem} {
		info, err := os.Stat(path)
		if err != nil || info.Size() == 0 {
			t.Errorf("profile %s missing or empty (err %v)", path, err)
		}
	}
	if code, _ := runCLI(t, "-cpuprofile", dir+"/no/such/dir/cpu.pprof"); code != 2 {
		t.Errorf("an unwritable profile path: exit %d, want 2", code)
	}
}
