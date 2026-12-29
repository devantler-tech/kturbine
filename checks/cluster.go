package checks

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// Cluster runs checks as Kubernetes Pods, for an engine that itself runs in a cluster.
//
// Network rules hold for a whole Pod, so one check is two Pods. "fetch" may reach the
// internet and runs nothing the repository contains. "check" may reach this file
// server only, and gets what "fetch" downloaded from it. The namespace needs a network
// rule for each, by the label kturbine/step. Only the rule for "check" is tested, before
// the checks start. The one for "fetch" is not.
type Cluster struct {
	API       string // the Kubernetes API
	TokenFile string // read for every call, because Kubernetes renews it
	HTTP      *http.Client
	Namespace string
	// Files is where a Pod reaches this file server.
	Files string
	// Dir holds the files of running checks.
	Dir string
	// Memory, CPUs and Disk bound one Pod.
	Memory, CPUs, Disk string
	// Slots bounds how many checks run at once.
	Slots chan struct{}
	// Pause is the time between two looks at a Pod.
	Pause time.Duration

	mu     sync.Mutex
	shared map[string]*file // by its secret address
}

type file struct {
	path  string
	write bool
	done  bool
}

const (
	stepLabel = "kturbine/step"
	// public are addresses on the internet that always answer.
	public = "1.1.1.1:443 [2606:4700:4700::1111]:443"
	// name is one that every open resolver knows.
	name = "proxy.golang.org."
	// maxHome bounds what fetch may hand over.
	maxHome = 4 << 30
	// patience is how many calls to the API may fail in a row.
	patience = 5
)

// BusyBox tar sets the directory mode before writing its children.
// The fetch and check Pods use the same image. GNU tar needs no workaround.
const writableDirs = `find "$HOME" -type d ! -perm -200 -exec chmod u+w {} +`

const fetchScript = `mkdir "$HOME"
curl -fsS -o /tmp/source "$KTURBINE_SOURCE"
tar -xf /tmp/source -C /work
rm /tmp/source
sh -ec "$KTURBINE_FETCH"
case "$(tar --version 2>&1)" in
  *"GNU tar"*) ;;
  *) ` + writableDirs + ` ;;
esac
tar -cf /tmp/home -C "$HOME" .
curl -fsS -T /tmp/home "$KTURBINE_HOME"`

// No check may reach the Kubernetes API or the internet, or ask for names. curl never connects when a rule
// stops it: it answers 7, or 28 with no time of a connection. With https it would
// also say that when only TLS gets no answer, so this asks with http. The files come first: they
// prove that the network works at all, so silence after that is the rule.
const unpackScript = `: "${KUBERNETES_SERVICE_HOST:?}" "${KUBERNETES_SERVICE_PORT:?}"
curl -fsS -o /tmp/source "$KTURBINE_SOURCE"
host=$KUBERNETES_SERVICE_HOST
case $host in *:*) host="[$host]" ;; esac
for address in "$host:$KUBERNETES_SERVICE_PORT" $KTURBINE_PUBLIC; do
  code=0
  took=$(curl -sk -m 5 -o /dev/null -w '%{time_connect}' "http://$address/") || code=$?
  case "$code $took" in "7 "*|"28 0.000000") ;; *) echo "the network is open (curl $code)"; exit 1 ;; esac
done
# A question for a name can carry data out, so nobody may answer one either.
code=0
took=$(curl -sk -m 5 -o /dev/null -w '%{time_namelookup}' "http://$KTURBINE_NAME/") || code=$?
case "$code $took" in "6 0.000000"|"28 0.000000") ;; *) echo "the network is open (names, curl $code)"; exit 1 ;; esac
mkdir "$HOME"
curl -fsS -o /tmp/home "$KTURBINE_HOME"
tar -xf /tmp/source -C /work
tar -xf /tmp/home -C "$HOME"
rm /tmp/source /tmp/home`

// place waits for a free slot and makes a directory with the source in it. The caller calls end.
func (c *Cluster) place(ctx context.Context, source []byte) (dir string, end func() error, err error) {
	select {
	case c.Slots <- struct{}{}:
	case <-ctx.Done():
		return "", nil, ctx.Err()
	}
	dir, err = os.MkdirTemp(c.Dir, "check-")
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, "source"), source, 0o600)
	}
	end = func() error {
		<-c.Slots
		return os.RemoveAll(dir)
	}
	if err != nil {
		return "", nil, errors.Join(err, end())
	}
	return dir, end, nil
}

// fetch downloads what the checks need into the file home.
func (c *Cluster) fetch(ctx context.Context, plan Plan, source, home string) error {
	from, up := c.share(source, false), c.share(home, true)
	defer c.forget(from, up)
	ctx, stop := context.WithTimeout(ctx, prepare)
	defer stop()
	fetch := c.container(plan, "fetch", fetchScript, map[string]string{"KTURBINE_SOURCE": from, "KTURBINE_HOME": up, "KTURBINE_FETCH": plan.Fetch})
	end, err := c.pod(ctx, "fetch", prepare, nil, fetch, 0)
	if err != nil {
		return fmt.Errorf("fetch: %w", err)
	}
	if end.code != 0 || end.reason != "Completed" {
		return fmt.Errorf("fetch: ended with %d %s: %s", end.code, end.reason, end.said)
	}
	return nil
}

func (c *Cluster) run(ctx context.Context, plan Plan, files []byte, home string) (passed bool, said string, err error) {
	dir, done, err := c.place(ctx, files)
	if err != nil {
		return false, "", err
	}
	defer func() { err = errors.Join(err, done()) }()
	source := filepath.Join(dir, "source")
	if home == "" {
		home = filepath.Join(dir, "home")
		if err := c.fetch(ctx, plan, source, home); err != nil {
			return false, "", err
		}
	}
	from, down := c.share(source, false), c.share(home, false)
	defer c.forget(from, down)
	unpack := c.container(plan, "unpack", unpackScript, map[string]string{"KTURBINE_SOURCE": from, "KTURBINE_HOME": down, "KTURBINE_PUBLIC": public, "KTURBINE_NAME": name})
	end, err := c.pod(ctx, "check", prepare+plan.Limit, unpack, c.container(plan, "check", plan.Check, nil), plan.Limit)
	switch {
	case err != nil:
		return false, "", fmt.Errorf("check: %w", err)
	case end.late:
		return false, fmt.Sprintf("the checks did not end within %s\n%s", plan.Limit, end.said), nil
	case end.code == 0 && end.reason == "Completed":
		return true, "", nil
	case end.code > 0 && end.reason == "Error" && !unjudged[end.code] && !machine.MatchString(end.said):
		return false, end.said, nil
	}
	return false, "", fmt.Errorf("the checks did not run to their end. Check the Pod status, memory and disk before retrying: %d %s: %s", end.code, end.reason, end.said)
}

// unjudged are exit codes of something else than a check: the program could not start, it
// was stopped from outside, or its real code was lost.
var unjudged = map[int]bool{125: true, 126: true, 127: true, 137: true, 143: true, 255: true}

type object = map[string]any

func (c *Cluster) container(plan Plan, name, script string, extra map[string]string) object {
	env := []object{{"name": "HOME", "value": "/home/check"}}
	for _, set := range []map[string]string{plan.Env, extra} {
		for _, name := range slices.Sorted(maps.Keys(set)) {
			value := set[name]
			env = append(env, object{"name": name, "value": literal(value)})
		}
	}
	limits := object{"cpu": c.CPUs, "memory": c.Memory, "ephemeral-storage": c.Disk}
	return object{
		"name": name, "image": plan.Image, "workingDir": "/work", "env": env,
		"command":   []string{"sh", "-ec", literal(script)},
		"resources": object{"limits": limits, "requests": limits},
		"securityContext": object{
			"allowPrivilegeEscalation": false, "readOnlyRootFilesystem": true, "runAsNonRoot": true, "capabilities": object{"drop": []string{"ALL"}},
		},
		"volumeMounts": []object{
			{"name": "work", "mountPath": "/work"}, {"name": "home", "mountPath": "/home"}, {"name": "tmp", "mountPath": "/tmp"},
		},
	}
}

// literal keeps a text as it is: Kubernetes replaces $(NAME), and $$ by $.
func literal(text string) string { return strings.ReplaceAll(text, "$", "$$") }

type ending struct {
	code   int
	reason string
	said   string
	late   bool // it was still running at its limit
}

type podStatus struct {
	Metadata struct{ DeletionTimestamp string }
	Status   struct {
		Phase, Reason, Message string
		Conditions             []struct{ Type, Status string }
		InitContainerStatuses  []containerStatus
		ContainerStatuses      []containerStatus
	}
}

func (p *podStatus) is(condition string) bool {
	return slices.ContainsFunc(p.Status.Conditions, func(c struct{ Type, Status string }) bool {
		return c.Type == condition && c.Status == "True"
	})
}

type containerStatus struct {
	State struct {
		Running    *struct{}
		Terminated *struct {
			ExitCode *int
			Reason   string
		}
	}
}

// pod runs one Pod to its end and removes it. A limit counts from the first look that
// finds the main container running, so pulling the image costs a check nothing.
func (c *Cluster) pod(ctx context.Context, step string, life time.Duration, before, main object, limit time.Duration) (end ending, err error) {
	volumes := []object{}
	for _, name := range []string{"work", "home", "tmp"} {
		volumes = append(volumes, object{"name": name, "emptyDir": object{"sizeLimit": c.Disk}})
	}
	spec := object{
		"restartPolicy": "Never", "activeDeadlineSeconds": int((life + 10*time.Minute).Seconds()), "terminationGracePeriodSeconds": 1,
		"automountServiceAccountToken": false, "enableServiceLinks": false,
		"securityContext": object{
			"runAsNonRoot": true, "runAsUser": 65532, "runAsGroup": 65532, "fsGroup": 65532, "seccompProfile": object{"type": "RuntimeDefault"},
		},
		"containers": []object{main}, "volumes": volumes,
	}
	if before != nil {
		spec["initContainers"] = []object{before}
		// The network drops a check's questions for names without an answer. With the usual settings each
		// lookup waits up to 40 seconds, and a test with many of them passes or fails by chance. The proof
		// in before still asks the cluster's own name server.
		spec["dnsConfig"] = object{"options": []object{{"name": "timeout", "value": "2"}, {"name": "attempts", "value": "1"}}}
	}
	name := "kturbine-" + step + "-" + strings.ToLower(rand.Text())
	defer func() {
		if gone := c.remove(context.WithoutCancel(ctx), name); gone != nil {
			err = errors.Join(err, fmt.Errorf("remove the Pod: %w", gone))
		}
	}()
	// A cancelled call may still make the Pod, after it was removed. So this one ends by itself.
	create, stop := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer stop()
	if _, _, err := c.call(create, http.MethodPost, "pods", object{
		"apiVersion": "v1", "kind": "Pod", "spec": spec,
		"metadata": object{"name": name, "labels": object{stepLabel: step}},
	}); err != nil {
		return end, err
	}
	asked, since := time.Now(), time.Time{}
	for failed := 0; ; {
		select {
		case <-ctx.Done():
			return end, ctx.Err()
		case <-time.After(c.Pause):
		}
		raw, code, err := c.call(ctx, http.MethodGet, "pods/"+name, nil)
		var now podStatus
		if err == nil {
			err = json.Unmarshal(raw, &now)
		}
		if err != nil {
			if failed++; code == http.StatusNotFound || failed == patience {
				return end, fmt.Errorf("the Pod went away: %w", err)
			}
			continue
		}
		failed = 0
		// Whatever ends now was stopped from outside.
		if now.Metadata.DeletionTimestamp != "" || now.is("DisruptionTarget") {
			return end, errors.New("the Pod is being removed by somebody else")
		}
		for _, first := range now.Status.InitContainerStatuses {
			done := first.State.Terminated
			if done == nil {
				continue
			}
			if done.ExitCode == nil {
				return end, errors.New("unpack ended without an exit code. Check the Pod status")
			}
			if *done.ExitCode != 0 {
				said, _ := c.said(ctx, name, "unpack")
				return end, fmt.Errorf("unpack ended with %d: %s", *done.ExitCode, said)
			}
		}
		for _, main := range now.Status.ContainerStatuses {
			if done := main.State.Terminated; done != nil && now.Status.Reason == "" {
				if done.ExitCode == nil {
					return end, fmt.Errorf("%s ended without an exit code. Check the Pod status", step)
				}
				// A nonzero exit alone cannot distinguish a bad patch from a
				// compiler killed by the machine or a disk that filled up.
				said, err := c.said(ctx, name, step)
				if err != nil && *done.ExitCode != 0 {
					return end, fmt.Errorf("%s ended with %d %s. Check access to the Pod log: %w", step, *done.ExitCode, done.Reason, err)
				}
				return ending{code: *done.ExitCode, reason: done.Reason, said: said}, nil
			}
			if main.State.Running != nil && since.IsZero() {
				since = time.Now()
			}
		}
		switch {
		case now.Status.Phase == "Failed" || now.Status.Phase == "Succeeded": // evicted, or over its deadline
			return end, fmt.Errorf("the Pod ended without a result: %s %s", now.Status.Reason, now.Status.Message)
		case limit > 0 && !since.IsZero() && time.Since(since) > limit:
			// A dead node looks the same for minutes: its Pod is "Running", but not ready.
			said, err := c.said(ctx, name, step)
			if !now.is("Ready") || err != nil {
				return end, errors.Join(errors.New("the checks are over their limit, but their node does not answer"), err)
			}
			return ending{late: true, said: said}, nil
		case since.IsZero() && time.Since(asked) > prepare:
			return end, errors.New("the Pod did not get ready")
		}
	}
}

// said returns the end of what a container printed, or why that is unknown.
func (c *Cluster) said(ctx context.Context, pod, container string) (string, error) {
	raw, _, err := c.call(ctx, http.MethodGet, "pods/"+pod+"/log?container="+url.QueryEscape(container)+"&tailLines=2000", nil)
	if err != nil {
		return "no output: " + err.Error(), err
	}
	return strings.ToValidUTF8(string(raw), "?"), nil
}

func (c *Cluster) call(ctx context.Context, method, path string, body any) ([]byte, int, error) {
	token, err := os.ReadFile(c.TokenFile)
	if err != nil {
		return nil, 0, err
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, 0, err
	}
	req, err := http.NewRequestWithContext(ctx, method, c.API+"/api/v1/namespaces/"+c.Namespace+"/"+path, bytes.NewReader(raw))
	if err != nil {
		return nil, 0, err
	}
	if body == nil {
		req.Body, req.ContentLength = http.NoBody, 0
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	if strings.Contains(path, "/log?") && resp.StatusCode == http.StatusOK {
		var end tail
		_, err = io.Copy(&end, resp.Body)
		return end, resp.StatusCode, err
	}
	answer, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err == nil && resp.StatusCode/100 != 2 {
		err = fmt.Errorf("kubernetes answered %d: %.500s", resp.StatusCode, answer)
	}
	return answer, resp.StatusCode, err
}

// remove ends a Pod and waits until the node says that its processes are gone. A grace
// period of 0 would only forget the Pod, and with it the rules that hold for it.
func (c *Cluster) remove(ctx context.Context, name string) error {
	method, path := http.MethodDelete, "pods/"+name+"?gracePeriodSeconds=1"
	return c.gone(ctx, func(ctx context.Context) (bool, error) {
		_, code, err := c.call(ctx, method, path, nil)
		if code == http.StatusNotFound {
			return true, nil
		}
		if err == nil { // It is on its way out. Until then, a busy API is asked again.
			method, path = http.MethodGet, "pods/"+name
		}
		return false, err
	})
}

func (c *Cluster) clean(ctx context.Context) error {
	which := "labelSelector=" + url.QueryEscape(stepLabel)
	if _, _, err := c.call(ctx, http.MethodDelete, "pods?gracePeriodSeconds=1&"+which, nil); err != nil {
		return err
	}
	return c.gone(ctx, func(ctx context.Context) (bool, error) {
		// Read all matching Pods. An empty partial page proves nothing.
		raw, _, err := c.call(ctx, http.MethodGet, "pods?"+which, nil)
		var left struct {
			Items    []struct{}
			Metadata struct{ Continue string }
		}
		if err == nil {
			err = json.Unmarshal(raw, &left)
		}
		if err == nil && (left.Items == nil || left.Metadata.Continue != "") {
			err = errors.New("incomplete list of check Pods")
		}
		return len(left.Items) == 0, err
	})
}

// gone asks until the answer is yes. On a node that is cut off it never is.
func (c *Cluster) gone(ctx context.Context, ask func(context.Context) (bool, error)) error {
	ctx, stop := context.WithTimeout(ctx, 2*time.Minute)
	defer stop()
	for {
		yes, err := ask(ctx)
		if yes && err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return errors.Join(errors.New("it did not end"), err)
		case <-time.After(c.Pause):
		}
	}
}

// share gives a file an address nobody can guess. It works once.
func (c *Cluster) share(path string, write bool) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.shared == nil {
		c.shared = map[string]*file{}
	}
	id := rand.Text()
	c.shared[id] = &file{path: path, write: write}
	return c.Files + "/" + id
}

func (c *Cluster) forget(addresses ...string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, address := range addresses {
		delete(c.shared, address[strings.LastIndex(address, "/")+1:])
	}
}

// ServeHTTP hands files to the Pods, and takes what fetch downloaded. The engine only
// stores that: it never opens it.
func (c *Cluster) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	f := c.shared[strings.TrimPrefix(r.URL.Path, "/")]
	ok := f != nil && !f.done && (f.write && r.Method == http.MethodPut || !f.write && r.Method == http.MethodGet)
	if ok {
		f.done = true
	}
	c.mu.Unlock()
	if !ok {
		http.NotFound(w, r)
		return
	}
	if !f.write {
		http.ServeFile(w, r, f.path)
		return
	}
	out, err := os.OpenFile(f.path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err == nil {
		_, err = io.Copy(out, http.MaxBytesReader(w, r.Body, maxHome))
		err = errors.Join(err, out.Close())
	}
	if err != nil {
		http.Error(w, "not stored", http.StatusInternalServerError)
	}
}
