package main

import (
	"encoding/json"
	"encoding/pem"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/devantler-tech/kturbine/checks"
)

func TestPodsUsesTheClusterItRunsIn(t *testing.T) {
	asked := ""
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = r.Header.Get("Authorization") + " " + r.URL.Path
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	defer api.Close()
	old := account
	account = t.TempDir()
	defer func() { account = old }()
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: api.Certificate().Raw})
	for name, raw := range map[string][]byte{"ca.crt": ca, "token": []byte("abc\n")} {
		if err := os.WriteFile(filepath.Join(account, name), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	c := config{State: t.TempDir()}
	settings := `{"memory":"6g","cpus":"2","cluster":{"namespace":"n","port":0,"dir":"DIR","disk":"500m","atOnce":2}}`
	if err := json.Unmarshal([]byte(strings.Replace(settings, "DIR", t.TempDir(), 1)), &c.Checks); err != nil {
		t.Fatal(err)
	}
	gate := &checks.Gate{}
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	t.Setenv("POD_IP", "127.0.0.1")
	if _, err := c.pods(gate); err == nil || gate.Cluster != nil {
		t.Fatalf("outside a cluster: %v", err)
	}
	host, port, _ := strings.Cut(strings.TrimPrefix(api.URL, "https://"), ":")
	t.Setenv("KUBERNETES_SERVICE_HOST", host)
	t.Setenv("KUBERNETES_SERVICE_PORT", port)
	stop, err := c.pods(gate)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stop() }()
	if got := gate.Cluster; got.Memory != "6Gi" || got.Disk != "500Mi" || cap(got.Slots) != 2 {
		t.Fatalf("%s %s %d", got.Memory, got.Disk, cap(got.Slots))
	}
	if err := gate.Clean(t.Context()); err != nil || asked != "Bearer abc /api/v1/namespaces/n/pods" {
		t.Fatalf("%q %v", asked, err)
	}
}

func TestOneAddressGetsFewConnections(t *testing.T) {
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &few{Listener: inner, open: map[string]int{}}
	defer func() { _ = f.Close() }()
	accepted := make(chan net.Conn, 2*perAddress)
	go func() {
		for {
			conn, err := f.Accept()
			if err != nil {
				return
			}
			accepted <- conn
		}
	}()
	dial := func() net.Conn {
		conn, err := net.Dial("tcp", inner.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		return conn
	}
	for range perAddress {
		dial()
	}
	extra := dial()
	_ = extra.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := extra.Read(make([]byte, 1)); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("one too many stayed open: %v", err)
	}
	first := <-accepted
	_, _ = first.Close(), first.Close() // the second one may not count
	dial()
	for range perAddress {
		select {
		case <-accepted:
		case <-time.After(5 * time.Second):
			t.Fatal("a closed connection still counts")
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.open["127.0.0.1"] != perAddress {
		t.Fatal(f.open)
	}
}
