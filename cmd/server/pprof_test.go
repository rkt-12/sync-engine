package main

import (
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
)

func TestPprof_ServesProfilesOnItsOwnListener(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	stop := servePprof(ln)
	defer stop()

	resp, err := http.Get("http://" + ln.Addr().String() + "/debug/pprof/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "goroutine") {
		t.Errorf("pprof index = %d, body lacks the profile list:\n%.200s", resp.StatusCode, body)
	}

	heap, err := http.Get("http://" + ln.Addr().String() + "/debug/pprof/heap")
	if err != nil {
		t.Fatal(err)
	}
	heap.Body.Close()
	if heap.StatusCode != http.StatusOK {
		t.Errorf("heap profile = %d, want 200", heap.StatusCode)
	}
}
