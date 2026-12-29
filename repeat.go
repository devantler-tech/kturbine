package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"text/tabwriter"
	"time"

	"github.com/devantler-tech/kturbine/cascade"
	"github.com/devantler-tech/kturbine/checks"
	"github.com/devantler-tech/kturbine/compare"
	"github.com/devantler-tech/kturbine/records"
	"github.com/devantler-tech/kturbine/work"
)

// getTheCode comes after the prompt of every repeat. It is the same for every option.
const getTheCode = `

GitHub, the web and the Go module proxy are out of reach in this run. The engine hands out the code. Get it like this:

mkdir -p task/modules task/code && cd task
curl -fsS %[1]s/modules | tar -xf - -C modules
curl -fsS %[1]s/source | tar -xf - -C code
cd code && git init -q -b main && git add -A -f
git -c user.name=task -c user.email=task@localhost -c commit.gpgsign=false commit -qm start

Go and the modules the tests need are there. Set this in every shell before you use Go:

export GOMODCACHE="$(git rev-parse --show-toplevel)/../modules/go/pkg/mod" GOPROXY=off GOFLAGS=-mod=readonly GOTOOLCHAIN=local

That first commit is the default branch. Do not use a tool that searches the web or opens web pages: the run ends at the first use.
`

func (c *config) checkRepeat() error {
	if c.Repeat == nil {
		return nil
	}
	at, err := url.Parse(c.Repeat.URL)
	if err != nil || at.Scheme != "http" || at.Host == "" || strings.Trim(at.Path, "/") != "" || c.Repeat.Listen == "" {
		return errors.New("repeat needs listen, and an url such as http://engine:8092")
	}
	for kind, options := range c.Repeat.Options {
		if len(options) < 2 {
			return fmt.Errorf("repeat for %s needs today's choice and another option", kind)
		}
		if err := c.options(options); err != nil {
			return fmt.Errorf("repeat for %s: %w", kind, err)
		}
		for _, o := range options {
			// A second step would read what the held-back tests said to the first.
			if l := c.Lanes[o.Steps[0].Lane]; len(o.Steps) != 1 || !l.Closed || l.Paid != nil || l.RunsPerTask < compare.Tries {
				return fmt.Errorf("repeat for %s: the option %q needs one step, on a closed lane that is not paid, with runsPerTask of %d or more", kind, o.Name, compare.Tries)
			}
		}
	}
	return nil
}

// repeats reads the list of merged changes to try again.
func (c *config) repeats(path string) ([]cascade.Task, error) {
	if c.Repeat == nil {
		return nil, errors.New("the settings have no repeat")
	}
	var list []struct {
		cascade.Task
		cascade.Repeat
	}
	if err := read(path, &list); err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, errors.New("the list is empty")
	}
	tasks := make([]cascade.Task, 0, len(list))
	for _, entry := range list {
		task, again := entry.Task, entry.Repeat
		if slices.ContainsFunc(tasks, func(t cascade.Task) bool { return t.ID == task.ID }) {
			return nil, fmt.Errorf("%s is there twice", task.ID)
		}
		if c.Repeat.Options[task.Type] == nil {
			return nil, fmt.Errorf("%s: there are no options for type %q", task.ID, task.Type)
		}
		repo, number, _ := strings.Cut(task.ID, "#")
		if repo == "" || number == "" || strings.Contains(task.Prompt, task.ID) || strings.Contains(task.Prompt, again.Held.Commit) {
			return nil, fmt.Errorf("%q needs owner/repository#number as its id, and a prompt that names neither that nor the merged commit", task.ID)
		}
		if err := errors.Join(usable(task.Prompt), checks.Complete(again)); err != nil {
			return nil, fmt.Errorf("%s: %w", task.ID, err)
		}
		raw, err := json.Marshal(entry)
		if err != nil {
			return nil, err
		}
		digest := sha256.Sum256(raw)
		again.Digest = hex.EncodeToString(digest[:])
		task.Repeat = &again
		tasks = append(tasks, task)
	}
	return tasks, nil
}

// compare prints what the repeats of a list showed. They are never added up with real work.
func (c *config) compare(out io.Writer, tasks []cascade.Task) error {
	book, err := records.Read(c.path("records"))
	if err != nil {
		return err
	}
	for _, list := range byType(tasks) {
		names := func(places []int) string {
			ids := []string{}
			for _, i := range places {
				ids = append(ids, list[i].ID)
			}
			return cmp.Or(strings.Join(ids, " "), "none")
		}
		sides, removed, best := c.set(list, book).Sides(c.ListPrices)
		_, _ = fmt.Fprintf(out, "%s, repeated tasks:\n\n", list[0].Type)
		table := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
		_, _ = fmt.Fprintln(table, "OPTION\tFINISHED\tACCEPTED\tWON\tLOST\tLIST PRICE PER ACCEPTED\tCHEAPER IN\tUNMEASURED\tREPEATED\tSTEPS")
		for i, s := range sides {
			won, lost, cheaper, worth := "-", "-", "-", "-"
			if i > 0 {
				won, lost, cheaper = strconv.Itoa(len(s.Won)), strconv.Itoa(len(s.Lost)), strconv.Itoa(s.Cheaper)
			}
			if s.Accepted > 0 {
				worth = s.Each().String()
			}
			if s.Unknown != "" {
				worth, cheaper = "?", "?"
			} else if i > 0 && sides[0].Unknown != "" {
				cheaper = "?"
			}
			_, _ = fmt.Fprintf(table, "%s\t%d\t%d\t%s\t%s\t%s\t%s\t%d\t%d\t%s\n", s.Option.Name, s.Finished, s.Accepted, won, lost, worth, cheaper, s.Unmeasured, s.Again, steps(s.Option.Steps))
		}
		if err := table.Flush(); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(out, "\nRemoved for all options: %s\n", names(removed))
		for i, s := range sides {
			_, _ = fmt.Fprintf(out, "%q: %s.", s.Option.Name, s.Answer)
			if i > 0 {
				_, _ = fmt.Fprintf(out, " Won: %s. Lost: %s.", names(s.Won), names(s.Lost))
			}
			_, _ = fmt.Fprintln(out)
		}
		if best != "" {
			_, _ = fmt.Fprintf(out, "The best that passed is %q.\n", best)
		}
		if _, err := fmt.Fprintln(out); err != nil {
			return err
		}
	}
	return nil
}

// byType splits the list, with the types in the order they first appear.
func byType(tasks []cascade.Task) (lists [][]cascade.Task) {
	for _, t := range tasks {
		i := slices.IndexFunc(lists, func(l []cascade.Task) bool { return l[0].Type == t.Type })
		if i < 0 {
			i = len(lists)
			lists = append(lists, nil)
		}
		lists[i] = append(lists[i], t)
	}
	return lists
}

// repeat works through the list until every option had every task. It ends at the first run
// that nobody could judge, because its reason is mostly there for the next one too.
func (c *config) repeat(ctx context.Context, out io.Writer, engine cascade.Engine, tasks []cascade.Task, store *work.Store, gate *checks.Gate, book *records.Book, finish func() error) (err error) {
	// Nothing leaves the engine: there is no claim, no branch and no draft.
	engine.Claim = func(ctx context.Context, _ cascade.Task) (context.Context, string, error) { return ctx, "repeat", nil }
	engine.Untouched = func(context.Context, cascade.Task) error { return nil }
	engine.Renew = func(string) error { return nil }
	engine.Publish = func(context.Context, cascade.Task, string) (string, error) { return "", nil }

	var code atomic.Pointer[string]                                        // the directory of the running task
	files := map[string]string{"/source": "source", "/modules": "modules"} // nothing else of it is handed out
	listener, err := net.Listen("tcp", c.Repeat.Listen)
	if err != nil {
		return err
	}
	server := &http.Server{ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 5 * time.Second, MaxHeaderBytes: 8 << 10,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			dir, name := code.Load(), files[r.URL.Path]
			if dir == nil || r.Method != http.MethodGet || name == "" {
				http.NotFound(w, r)
				return
			}
			http.ServeFile(w, r, filepath.Join(*dir, name))
		})}
	go func() { _ = server.Serve(&few{Listener: listener, open: map[string]int{}}) }()
	defer func() { err = errors.Join(err, server.Close()) }()

	for _, list := range byType(tasks) {
		for {
			place, option, left := c.set(list, book).Next()
			if !left {
				break
			}
			if err := engine.Ledger.Check(); err != nil {
				return err
			}
			record, err := c.tryAgain(ctx, engine, list[place], option, store, gate, &code)
			if errors.Is(err, cascade.ErrStillRunning) {
				err = errors.Join(err, insist(ctx, finish))
			}
			if record.Task != "" {
				err = errors.Join(err, json.NewEncoder(out).Encode(record))
			}
			if err != nil {
				return err
			}
			if record.Outcome == cascade.Held {
				return fmt.Errorf("%s with %q was not judged: %s", record.Task, option.Name, record.Attempts[0].Detail)
			}
		}
	}
	return nil
}

// set is the comparison for tasks of one type.
func (c *config) set(tasks []cascade.Task, book *records.Book) compare.Set {
	set := compare.Set{Options: c.Repeat.Options[tasks[0].Type], Runs: book.Repeats()}
	for _, t := range tasks {
		set.Tasks = append(set.Tasks, t.Repeat.Digest)
	}
	return set
}

func (c *config) tryAgain(ctx context.Context, engine cascade.Engine, task cascade.Task, option cascade.Workflow, store *work.Store, gate *checks.Gate, code *atomic.Pointer[string]) (record cascade.Record, err error) {
	merged, err := store.Merged(ctx, task)
	if err != nil {
		return record, fmt.Errorf("%s: %w", task.ID, err)
	}
	defer func() { err = errors.Join(err, os.RemoveAll(merged.Dir())) }()
	// The modules can be large. In a cluster there is a volume for that, beside the records.
	dir := merged.Dir()
	if gate.Cluster != nil {
		if dir, err = os.MkdirTemp(gate.Cluster.Dir, "repeat-"); err != nil {
			return record, err
		}
		defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	}
	source, err := merged.Git(ctx, "archive", "--format=tar", merged.Base+"^{tree}") // of a commit it would name the commit
	if err != nil {
		return record, err
	}
	if err := os.WriteFile(filepath.Join(dir, "source"), source, 0o600); err != nil {
		return record, err
	}
	again := *task.Repeat
	again.Modules = filepath.Join(dir, "modules")
	if err := gate.Download(ctx, again, merged, again.Modules); err != nil {
		return record, fmt.Errorf("%s: %w", task.ID, err)
	}
	task.Repeat = &again
	task.Prompt += fmt.Sprintf(getTheCode, strings.TrimSuffix(c.Repeat.URL, "/")) + work.Instructions
	code.Store(&dir)
	defer code.Store(nil)
	return engine.Run(ctx, task, option)
}
