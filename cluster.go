package main

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/devantler-tech/kturbine/checks"
)

// account is where Kubernetes puts what a Pod may use its API with.
var account = "/var/run/secrets/kubernetes.io/serviceaccount"

// binary turns 6g into 6Gi. To Kubernetes, 6m would be a fraction of one byte.
func binary(size string) string {
	return strings.ToUpper(size) + "i"
}

// pods lets the gate run its checks in the cluster the engine runs in.
func (c *config) pods(gate *checks.Gate) (stop func() error, err error) {
	// An address, not a name: a check may not ask for names, because a question can carry data out.
	self := os.Getenv("POD_IP")
	host, port := os.Getenv("KUBERNETES_SERVICE_HOST"), os.Getenv("KUBERNETES_SERVICE_PORT")
	if host == "" || port == "" || net.ParseIP(self) == nil {
		return nil, errors.New("this is not a Pod, or POD_IP is not set")
	}
	ca, err := os.ReadFile(account + "/ca.crt")
	if err != nil {
		return nil, err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		return nil, errors.New("the cluster's certificate cannot be read")
	}
	set := c.Checks.Cluster
	address := net.JoinHostPort(self, strconv.Itoa(set.Port))
	cluster := &checks.Cluster{
		API: "https://" + net.JoinHostPort(host, port), TokenFile: account + "/token",
		HTTP: &http.Client{Timeout: time.Minute, Transport: &http.Transport{
			TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
		}},
		Namespace: set.Namespace, Files: "http://" + address, Dir: filepath.Join(set.Dir, "kturbine-checks"),
		Memory: binary(c.Checks.Memory), CPUs: c.Checks.CPUs, Disk: binary(set.Disk),
		Slots: make(chan struct{}, set.AtOnce), Pause: 2 * time.Second,
	}
	// What an engine that died has left is of no use.
	if err := errors.Join(os.RemoveAll(cluster.Dir), os.Mkdir(cluster.Dir, 0o700)); err != nil {
		return nil, err
	}
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return nil, err
	}
	// Untrusted checks can reach this server, so none may use it up.
	server := &http.Server{Handler: cluster, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 5 * time.Second, MaxHeaderBytes: 8 << 10}
	go func() { _ = server.Serve(&few{Listener: listener, open: map[string]int{}}) }()
	gate.Cluster = cluster
	return server.Close, nil
}

// perAddress is how many connections one Pod may have open.
const perAddress = 8

// few closes the connections an address opens beyond its share.
type few struct {
	net.Listener
	mu   sync.Mutex
	open map[string]int
}

func (f *few) Accept() (net.Conn, error) {
	for {
		conn, err := f.Listener.Accept()
		if err != nil {
			return nil, err
		}
		from, _, _ := net.SplitHostPort(conn.RemoteAddr().String())
		f.mu.Lock()
		ok := f.open[from] < perAddress
		if ok {
			f.open[from]++
		}
		f.mu.Unlock()
		if ok {
			return &counted{Conn: conn, end: sync.OnceFunc(func() { f.closed(from) })}, nil
		}
		_ = conn.Close()
	}
}

func (f *few) closed(from string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.open[from]--; f.open[from] == 0 {
		delete(f.open, from)
	}
}

type counted struct {
	net.Conn
	end func()
}

func (c *counted) Close() error {
	c.end()
	return c.Conn.Close()
}
