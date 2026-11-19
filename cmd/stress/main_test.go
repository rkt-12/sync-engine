package main

import (
	"bytes"
	"testing"
)

func TestStressCLI_RejectsBadArguments(t *testing.T) {
	for _, args := range [][]string{{"-clients", "0"}, {"-ops", "0"}, {"-window", "0"}, {"-nope"}} {
		var out, errOut bytes.Buffer
		if code := run(args, &out, &errOut); code != 2 {
			t.Errorf("args %v: exit %d, want 2", args, code)
		}
	}
}

func TestStressCLI_AnUnreachableServerIsAnErrorExit(t *testing.T) {
	var out, errOut bytes.Buffer
	code := run([]string{"-url", "ws://127.0.0.1:1/ws", "-clients", "1", "-ops", "1", "-timeout", "3s"}, &out, &errOut)
	if code != 1 || errOut.Len() == 0 {
		t.Errorf("exit %d, stderr %q; want exit 1 with a message", code, errOut.String())
	}
}
