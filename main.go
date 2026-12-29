// Command kturbine finishes what its last start left, and then works on one task.
// A lane that costs money per call reaches its model through the meter, which runs in here.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"

	"strings"
	"syscall"
	"time"

	"github.com/devantler-tech/kturbine/budget"
	"github.com/devantler-tech/kturbine/cascade"
	"github.com/devantler-tech/kturbine/checks"
	"github.com/devantler-tech/kturbine/claim"
	"github.com/devantler-tech/kturbine/draft"
	"github.com/devantler-tech/kturbine/kagent"
	"github.com/devantler-tech/kturbine/meter"
	"github.com/devantler-tech/kturbine/records"
	"github.com/devantler-tech/kturbine/work"
)

type config struct {
	// State is a directory that outlives the process. One engine uses it at a time.
	State string `json:"state"`
	// Stop is the stop switch: while this file exists, nothing starts. Its directory has to exist.
	Stop string `json:"stop"`
	// Workflows maps a type of task to the reviewed options for it.
	Workflows map[string]cascade.Choice `json:"workflows"`
	Lanes     map[string]lane           `json:"lanes"`
	// ListPrices are the public prices of the models. The report weighs tokens with them.
	ListPrices map[string]records.Prices `json:"listPrices"`
	// Repeat is needed to try merged changes again.
	Repeat *struct {
		// Listen is where the engine hands out the code, and URL is how an agent reaches that.
		Listen string `json:"listen"`
		URL    string `json:"url"`
		// Options maps a type of task to the options to compare. The first is today's choice.
		Options map[string][]cascade.Workflow `json:"options"`
	} `json:"repeat"`
	Kagent struct {
		URL     string            `json:"url"`
		Headers map[string]string `json:"headers"`
	} `json:"kagent"`
	// SessionMinutes is how long an agent may work on one attempt.
	SessionMinutes int `json:"sessionMinutes"`
	GitHub         struct {
		API   string `json:"api"`   // the GraphQL endpoint
		Clone string `json:"clone"` // what comes before owner/repository
		// TokenFile is read again before every call, because an App's token lasts an hour.
		TokenFile string `json:"tokenFile"`
	} `json:"github"`
	Scripts struct {
		Claim string `json:"claim"` // agent-claim.sh
		Text  string `json:"text"`  // pr-body-contract.sh
	} `json:"scripts"`
	Checks struct {
		Docker string `json:"docker"`
		Memory string `json:"memory"`
		CPUs   string `json:"cpus"`
		// Cluster replaces Docker when the engine itself runs in Kubernetes.
		Cluster *struct {
			Namespace string `json:"namespace"`
			// Port is where the file server for the checks listens, on the address in POD_IP.
			Port int    `json:"port"`
			Disk string `json:"disk"`
			// Dir holds what the checks download. It needs a volume of its own: a full one must
			// not stop the records.
			Dir    string `json:"dir"`
			AtOnce int    `json:"atOnce"`
		} `json:"cluster"`
	} `json:"checks"`
	// Meter is needed as soon as a lane costs money per call.
	Meter *struct {
		// Listen is where the paid agents find their model, at /lanes/<lane>. Nothing else
		// may lead them to one: the network rules around them have to see to that.
		Listen string  `json:"listen"`
		Month  dollars `json:"month"`
		Day    dollars `json:"day"`
		Task   dollars `json:"task"`
	} `json:"meter"`
	MaxLines int `json:"maxLines"`
	MaxFiles int `json:"maxFiles"`
}

// dollars are US dollars.
type dollars float64

func (d dollars) micro() budget.Micro { return budget.USD(float64(d)) }

type lane struct {
	Agent       string `json:"agent"` // namespace/name
	RunsPerDay  int64  `json:"runsPerDay"`
	RunsPerTask int64  `json:"runsPerTask"`
	// SubAgents is "off", or empty for a lane whose harness names their models too.
	SubAgents string `json:"subAgents"`
	// Closed says that the network rules keep this lane's agent away from GitHub, the web and
	// the module proxy. Only such a lane may repeat merged changes, and it can do nothing else.
	Closed bool `json:"closed"`
	// Paid is set for a lane whose calls cost money: its model, its prices, and the
	// address behind the meter that adds the credential.
	Paid *meter.Lane `json:"paid"`
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := command(ctx, os.Args[1:], os.Stdout, checks.Reviewed())
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "kturbine:", err)
		os.Exit(1)
	}
}

func command(ctx context.Context, args []string, out io.Writer, plans map[string]checks.Plan) error {
	if handled, err := commandHelp(args, out); handled {
		return err
	}
	if len(args) > 0 {
		switch args[0] {
		case "judge-sample":
			return judgeSample(args[1:], out)
		case "market-changes":
			return reportMarketChanges(args[1:], out)
		case "market-candidates":
			return reportMarketCandidates(args[1:], out)
		case "market-update":
			return updateMarket(ctx, marketAddress, args[1:], out)
		case "market-import":
			return importMarketCatalog(args[1:], out)
		}
	}
	flags := flag.NewFlagSet("kturbine", flag.ContinueOnError)
	addLane := flags.String("add-lane", "", "start counting the runs of a lane that is new in the settings, and end")
	path := flags.String("config", "", "the reviewed settings, as JSON")
	create := flags.Bool("create", false, "make a new, empty state directory and end")
	taskPath := flags.String("task", "", "the task, as JSON; without it only the last start is finished")
	judge := flags.Bool("judge", false, "look up on GitHub what became of the drafts, record it, and end")
	judgePreview := flags.Bool("judge-preview", false, "compare the two judge rules on due drafts without recording verdicts")
	report := flags.Bool("report", false, "print what an accepted result costs with each option, and end")
	repeatPath := flags.String("repeat", "", "try the merged changes in this list again with every option, as JSON; it opens no drafts")
	open := flags.Bool("draft", false, "open a draft pull request; without it the finished change is only shown")
	flags.SetOutput(io.Discard)
	if len(args) == 1 && args[0] == "help" {
		return engineHelp(flags, out)
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return engineHelp(flags, out)
		}
		return fmt.Errorf("%w. Run kturbine -h", err)
	}
	if flags.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q. Run kturbine -h", flags.Arg(0))
	}
	if err := checkActions(flags); err != nil {
		return err
	}
	if *path == "" {
		return errors.New("engine commands require -config settings.json. Run kturbine -h for offline commands")
	}
	var c config
	if err := read(*path, &c); err != nil {
		return fmt.Errorf("settings: %w", err)
	}
	if err := c.check(); err != nil {
		return fmt.Errorf("check the settings in %q: %w", *path, err)
	}
	if *create {
		return c.create(ctx)
	}
	if *addLane != "" {
		if _, exists := c.Lanes[*addLane]; !exists {
			return fmt.Errorf("there is no lane %q in the settings. Add the lane to the settings first", *addLane)
		}
		err := budget.Create(c.path("runs-" + *addLane))
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("lane %q already has a ledger. Check the settings and run without -add-lane", *addLane)
		}
		return err
	}
	if *judgePreview {
		return c.previewJudge(ctx, out, time.Now())
	}
	if *judge || *report {
		if *repeatPath != "" {
			tasks, err := c.repeats(*repeatPath)
			if err != nil {
				return fmt.Errorf("repeat: %w", err)
			}
			return c.compare(out, tasks)
		}
		if *report {
			err := c.report(out)
			if errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("no run records yet. Check the state directory and previous runs: %w", err)
			}
			return err
		}
		return c.judge(ctx, out, time.Now)
	}
	if *repeatPath != "" {
		tasks, err := c.repeats(*repeatPath)
		if err != nil {
			return fmt.Errorf("repeat: %w", err)
		}
		return c.run(ctx, out, plans, nil, tasks, false)
	}
	var task *cascade.Task
	if *taskPath != "" {
		task = &cascade.Task{}
		if err := read(*taskPath, task); err != nil {
			return fmt.Errorf("task: %w", err)
		}
		// Asked before an agent starts, not after its work.
		repo, _, _ := strings.Cut(task.ID, "#")
		if _, exists := plans[repo]; !exists {
			return fmt.Errorf("task: there are no checks for %q. Use a repository with a reviewed check plan", repo)
		}
		if _, exists := c.Workflows[task.Type]; !exists {
			return fmt.Errorf("task: there is no workflow for type %q", task.Type)
		}
		if err := usable(task.Prompt); err != nil {
			return fmt.Errorf("task: %w", err)
		}
		if task.Difficulty == "" {
			task.Difficulty = cascade.Sensitive
		}
		if !task.Difficulty.Known() {
			return fmt.Errorf("task: there is no difficulty %q", task.Difficulty)
		}
	}
	return c.run(ctx, out, plans, task, nil, *open)
}

func usable(prompt string) error {
	if strings.TrimSpace(prompt) == "" {
		return errors.New("the prompt is empty")
	}
	if strings.HasPrefix(strings.TrimSpace(prompt), "/") {
		return errors.New("the prompt may not start with a slash, an agent could read it as a command")
	}
	return nil
}

func read(path string, into any) error {
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("%w. Check the file path and read permissions", err)
	}
	defer func() { _ = file.Close() }()

	// jsontext rejects repeated object names, including escaped spellings.
	// Keep the existing field and number decoding for saved files.
	input := jsontext.NewDecoder(file)
	raw, err := input.ReadValue()
	if errors.Is(err, io.EOF) {
		return fmt.Errorf("%q is empty. Supply one JSON value", path)
	}
	if err != nil {
		return fmt.Errorf("check the JSON in %q: %w", path, err)
	}
	if _, isConfig := into.(*config); isConfig && raw.Kind() != '{' {
		return fmt.Errorf("use a JSON object for the settings in %q", path)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		return fmt.Errorf("check the JSON in %q: %w", path, err)
	}
	if _, err := input.ReadToken(); !errors.Is(err, io.EOF) {
		return fmt.Errorf("%q has more than one JSON value or trailing data. Keep one value", path)
	}
	return nil
}

var size = regexp.MustCompile(`^[1-9][0-9]*[mMgG]$`)

var decimal = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?$`)

func (c *config) check() error {
	for _, setting := range []struct{ name, value string }{
		{"state", c.State}, {"stop", c.Stop}, {"kagent.url", c.Kagent.URL}, {"github.api", c.GitHub.API},
		{"github.clone", c.GitHub.Clone}, {"github.tokenFile", c.GitHub.TokenFile}, {"scripts.claim", c.Scripts.Claim},
		{"scripts.text", c.Scripts.Text}, {"checks.memory", c.Checks.Memory}, {"checks.cpus", c.Checks.CPUs},
	} {
		if strings.TrimSpace(setting.value) == "" {
			return fmt.Errorf("%s is missing", setting.name)
		}
	}
	// From another directory a relative stop switch would be another file.
	for _, path := range []string{c.State, c.Stop, c.GitHub.TokenFile, c.Scripts.Claim, c.Scripts.Text} {
		if !filepath.IsAbs(path) {
			return fmt.Errorf("%q has to be an absolute path", path)
		}
	}
	if pods := c.Checks.Cluster; (pods == nil) == (c.Checks.Docker == "") {
		return errors.New("checks needs either docker or cluster")
	} else if pods != nil && (pods.Namespace == "" || pods.Port <= 0 || !filepath.IsAbs(pods.Dir) || strings.HasPrefix(filepath.Clean(pods.Dir)+"/", filepath.Clean(c.State)+"/") || !size.MatchString(pods.Disk) || pods.AtOnce <= 0) {
		return errors.New("checks.cluster needs namespace, port, disk, atOnce, and a dir outside the state")
	}
	// Docker reads 0 as "no limit".
	if cpus, err := strconv.ParseFloat(c.Checks.CPUs, 64); err != nil || cpus <= 0 || !decimal.MatchString(c.Checks.CPUs) || !size.MatchString(c.Checks.Memory) {
		return errors.New("checks.cpus needs a number above zero, and checks.memory one such as 6g")
	}
	if c.SessionMinutes <= 0 || c.MaxLines <= 0 || c.MaxFiles <= 0 {
		return errors.New("sessionMinutes, maxLines and maxFiles need a number above zero")
	}
	for name, l := range c.Lanes {
		if name == "" || name != filepath.Base(name) || l.Agent == "" || l.RunsPerDay <= 0 || l.RunsPerTask <= 0 {
			return fmt.Errorf("lane %q needs a plain name, an agent and both limits", name)
		}
		if l.SubAgents != "" && l.SubAgents != "off" {
			return fmt.Errorf("lane %q: subAgents can only be off", name)
		}
	}
	for model, p := range c.ListPrices {
		// Output is never free, and a price that was left out would make a model look cheap.
		if !(p.Input > 0 && p.Cached > 0 && p.Written >= 0 && p.Output > 0) {
			return fmt.Errorf("listPrices %q needs input, cached and output, in dollars per million tokens", model)
		}
	}
	paid := c.paid()
	if (len(paid) > 0) != (c.Meter != nil) {
		return errors.New("a paid lane needs the meter, and the meter a paid lane")
	}
	if m := c.Meter; m != nil {
		if m.Listen == "" || m.Task <= 0 || m.Day < m.Task || m.Month < m.Day {
			return errors.New("meter needs listen, and limits above zero: task, then day, then month, none below the one before")
		}
		if _, err := meter.New(nil, paid, nil); err != nil {
			return fmt.Errorf("meter: %w", err)
		}
	}
	for kind, choice := range c.Workflows {
		if err := c.choice(choice); err != nil {
			return fmt.Errorf("workflow for %s: %w", kind, err)
		}
	}
	return c.checkRepeat()
}

var effort = regexp.MustCompile(`^[a-z]+$`)

func (c *config) choice(choice cascade.Choice) error {
	if len(choice.Options) == 0 {
		return errors.New("it needs an option")
	}
	if !(choice.Accepted >= 0 && choice.Accepted <= 1) || len(choice.Options) > 1 && choice.Accepted == 0 {
		return errors.New("several options need accepted, the share that has to be accepted, above 0 and up to 1")
	}
	lists := [][]cascade.Workflow{choice.Options}
	for difficulty, proven := range choice.Proven {
		if !difficulty.Known() || len(proven) == 0 || choice.Accepted == 0 {
			return fmt.Errorf("proven %q needs a known difficulty, an option, and accepted above 0", difficulty)
		}
		lists = append(lists, proven)
	}
	for _, list := range lists {
		if err := c.options(list); err != nil {
			return err
		}
		for _, flow := range list {
			for _, step := range flow.Steps {
				if c.Lanes[step.Lane].Closed {
					return fmt.Errorf("lane %q is closed, so its agent can't get the code of an open issue", step.Lane)
				}
			}
		}
	}
	return nil
}

// options checks what every option needs, for real work and for repeats.
func (c *config) options(options []cascade.Workflow) error {
	for i, flow := range options {
		if len(flow.Steps) > 2 {
			return fmt.Errorf("option %q needs one or two steps", flow.Name)
		}
		if flow.Name == "" || len(flow.Steps) == 0 {
			return errors.New("an option needs a name and its steps")
		}
		for _, other := range options[:i] {
			if other.Name == flow.Name || slices.Equal(other.Steps, flow.Steps) {
				return fmt.Errorf("the options %q and %q are the same", other.Name, flow.Name)
			}
		}
		for _, step := range flow.Steps {
			if _, exists := c.Lanes[step.Lane]; !exists {
				return fmt.Errorf("there is no lane %q", step.Lane)
			}
			if step.Model == "" {
				return fmt.Errorf("lane %q needs its model", step.Lane)
			}
			if !effort.MatchString(step.Effort) || step.Effort == kagent.Unknown {
				return fmt.Errorf("lane %q needs its effort, the reasoning level, such as high", step.Lane)
			}
			if strings.Contains(strings.ToLower(step.Model), "fable") {
				return errors.New("a Fable model may not run here")
			}
			if p := c.Lanes[step.Lane].Paid; p != nil && p.Model != step.Model {
				return fmt.Errorf("lane %q pays for %s, not for %s", step.Lane, p.Model, step.Model)
			}
			if kagent.Claude(step.Model) && c.Lanes[step.Lane].SubAgents != "off" {
				return fmt.Errorf("lane %q runs a Claude model, so it needs subAgents: off", step.Lane)
			}
		}
	}
	return nil
}

// paid returns the lanes whose calls cost money.
func (c *config) paid() map[string]meter.Lane {
	paid := map[string]meter.Lane{}
	for name, l := range c.Lanes {
		if l.Paid != nil {
			paid[name] = *l.Paid
		}
	}
	return paid
}

func (c *config) path(name string) string { return filepath.Join(c.State, name) }

func (c *config) token(context.Context) (string, error) {
	raw, err := os.ReadFile(c.GitHub.TokenFile)
	if err != nil {
		return "", err
	}
	if token := strings.TrimSpace(string(raw)); token != "" {
		return token, nil
	}
	return "", errors.New("the token file is empty")
}

// judge records what became of the drafts that are due for a look. What GitHub does not
// say stays unrecorded, and the next time asks again.
func (c *config) judge(ctx context.Context, out io.Writer, now func() time.Time) (err error) {
	book, err := records.Open(c.path("records"))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, book.Close()) }()
	github := c.hub()
	for _, d := range book.Waiting() {
		at := now()
		fate, unread := github.Fate(ctx, d, at)
		if unread != nil {
			err = errors.Join(err, fmt.Errorf("%s: %w", d.Pull, unread))
			continue
		}
		if fate == "" {
			continue
		}
		verdict := records.Verdict{Time: at.UTC(), Pull: d.Pull, Fate: fate, RuleVersion: draft.FateRuleVersion}
		if failed := book.Judge(verdict); failed != nil {
			return errors.Join(err, failed)
		}
		if _, failed := fmt.Fprintln(out, d.Pull, fate); failed != nil {
			return errors.Join(err, failed)
		}
	}
	return err
}

func (c *config) previewJudge(ctx context.Context, out io.Writer, now time.Time) (err error) {
	book, err := records.Read(c.path("records"))
	if err != nil {
		return err
	}
	github := c.hub()
	for _, d := range book.Waiting() {
		fates, unread := github.CompareFate(ctx, d, now)
		if unread != nil {
			err = errors.Join(err, fmt.Errorf("%s: %w", d.Pull, unread))
			continue
		}
		if fates.Current == "" {
			continue
		}
		_, failed := fmt.Fprintf(out, "%s rule %d %s, rule %d %s\n", d.Pull,
			draft.FateRuleVersion, fates.Current, draft.PreviewFateRuleVersion, fates.Preview)
		if failed != nil {
			return errors.Join(err, failed)
		}
	}
	return err
}

func judgeSample(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("judge-sample", flag.ContinueOnError)
	path := flags.String("records", "", "the private records file to read")
	batch := flags.Int("batch", 0, "the one-based batch of 30 first verdicts to sample")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *path == "" || *batch < 1 || flags.NArg() != 0 {
		return errors.New("judge-sample requires -records and a positive -batch")
	}
	book, err := records.Read(*path)
	if err != nil {
		return err
	}
	pulls, err := book.SecondLook(*batch)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(pulls)
}

func (c *config) hub() *draft.GitHub {
	return &draft.GitHub{URL: c.GitHub.API, HTTP: &http.Client{}, Token: c.token, Text: draft.Contract(c.Scripts.Text)}
}

func (c *config) run(ctx context.Context, out io.Writer, plans map[string]checks.Plan, task *cascade.Task, repeats []cascade.Task, open bool) (err error) {
	shut := func(end func() error) { err = errors.Join(err, end()) }
	// The claims come first: their lock keeps a second engine away from everything below.
	claims, err := claim.Open(c.path("claims"), claim.Script(c.Scripts.Claim, c.token))
	if err != nil {
		return err
	}
	defer shut(claims.Close)
	limits := budget.Limits{} // without a paid lane they stay at zero
	if m := c.Meter; m != nil {
		limits = budget.Limits{Month: m.Month.micro(), Day: m.Day.micro(), Run: m.Task.micro()}
	}
	ledger, err := budget.Open(c.path("money"), c.Stop, limits, time.Now)
	if err != nil {
		return err
	}
	defer shut(ledger.Close)
	book, err := records.Open(c.path("records"))
	if err != nil {
		return err
	}
	defer shut(book.Close)
	agents, alone, runs := map[string]string{}, map[string]bool{}, map[string]*budget.Runs{}
	for name, l := range c.Lanes {
		r, err := budget.OpenRuns(c.path("runs-"+name), c.Stop, l.RunsPerDay, l.RunsPerTask, time.Now)
		if err != nil {
			return fmt.Errorf("lane %s: %w", name, err)
		}
		defer shut(r.Close)
		agents[name], alone[name], runs[name] = l.Agent, l.SubAgents == "off", r
	}

	store := &work.Store{Dir: c.path("work"), MaxLines: c.MaxLines, MaxFiles: c.MaxFiles,
		URL: func(repo string) string { return c.GitHub.Clone + repo }}
	github := c.hub()
	gate := &checks.Gate{Plans: plans, Docker: c.Checks.Docker, Memory: c.Checks.Memory, CPUs: c.Checks.CPUs, Label: "kturbine-check"}
	if c.Checks.Cluster != nil {
		stop, err := c.pods(gate)
		if err != nil {
			return fmt.Errorf("checks.cluster: %w", err)
		}
		defer shut(stop)
	}
	openRun := func(lane, run string) (func() error, error) { return runs[lane].OpenRun(lane, run) }
	if c.Meter != nil {
		paid, stop, err := c.meter(ledger)
		if err != nil {
			return fmt.Errorf("meter: %w", err)
		}
		defer shut(stop)
		openRun = func(lane, run string) (func() error, error) {
			release, err := runs[lane].OpenRun(lane, run)
			if err != nil || c.Lanes[lane].Paid == nil {
				return release, err
			}
			return paid.OpenRun(lane, run)
		}
	}
	client := &kagent.Client{
		URL: c.Kagent.URL, HTTP: &http.Client{}, Headers: c.Kagent.Headers, Agents: agents, Alone: alone, Notes: c.path("notes"),
		Poll: 5 * time.Second, Limit: time.Duration(c.SessionMinutes) * time.Minute, Grace: 2 * time.Minute,
		Open:    openRun,
		Allowed: ledger.Check, Collect: store.Collect,
		// A session ending is only the first cleanup step. FreeAll gives
		// claims back after the workers and unfinished runs are settled.
		Free: func(string) error { return nil },
	}
	engine := cascade.Engine{
		Runner: client, Gate: gate, Ledger: ledger, Claim: claims.Claim, Free: claims.Free, Renew: claims.Renew,
		Untouched: github.Untouched, Publish: github.Publish, Settle: github.Settle, Discard: work.Discard, Now: time.Now,
	}
	var last cascade.Record
	engine.Save = func(r cascade.Record) error {
		last = r
		return book.Add(r)
	}
	if open {
		engine.Checkpoint = book.Checkpoint
	} else {
		engine.Publish = func(ctx context.Context, _ cascade.Task, workspace string) (string, error) {
			return "", show(ctx, out, github, workspace)
		}
	}

	// A session of a lane that is gone from the settings could not be ended.
	notes, err := os.ReadDir(c.path("notes"))
	if err != nil {
		return err
	}
	for _, note := range notes {
		// Only a renamed note can start a session. Sweep the staging files
		// here under the engine lock, including those of removed lanes.
		if strings.HasSuffix(note.Name(), ".json.new") && note.Type().IsRegular() {
			if err := os.Remove(filepath.Join(client.Notes, note.Name())); err != nil {
				return fmt.Errorf("check permission to remove unfinished session notes: %w", err)
			}
		}
		if name, ok := strings.CutSuffix(note.Name(), ".json"); ok && agents[name] == "" {
			return fmt.Errorf("lane %q still has a session, put it back into the settings", name)
		}
	}
	finish := func() error {
		// Sessions first: they cost something, and ending them needs neither Docker nor GitHub.
		var running error
		for name := range c.Lanes {
			running = errors.Join(running, client.Recover(ctx, name))
		}
		if running != nil {
			return fmt.Errorf("a session is not over: %w", running)
		}
		if err := gate.Clean(ctx); err != nil {
			return fmt.Errorf("old check containers: %w", err)
		}
		left, err := store.Left()
		if err != nil {
			return err
		}
		if err := engine.Recover(ctx, book.Unfinished(), left); err != nil {
			return fmt.Errorf("the last work is not settled: %w", err)
		}
		return claims.FreeAll()
	}
	if err := insist(ctx, finish); err != nil {
		return err
	}
	if repeats != nil {
		return c.repeat(ctx, out, engine, repeats, store, gate, book, finish)
	}
	if task == nil {
		return nil
	}
	if err := ledger.Check(); err != nil { // before anything is claimed
		return err
	}
	if pull := book.Delivered(task.ID); pull != "" {
		return fmt.Errorf("task %s already has draft %s. Check its review before retrying", task.ID, pull)
	}
	task.Prompt += work.Instructions
	if !task.Urgent {
		urgent, err := github.Urgent(ctx, *task)
		if err != nil { // never a reason to leave the task undone
			fmt.Fprintln(os.Stderr, "kturbine: the task counts as not urgent:", err)
		}
		task.Urgent = urgent
	}
	option, spared, err := c.pick(book, *task, time.Now())
	if err != nil {
		return err
	}
	task.Spare = spared
	record, err := engine.Run(ctx, *task, option)
	if errors.Is(err, cascade.ErrStillRunning) || errors.Is(err, cascade.ErrUnsettled) {
		left := insist(ctx, finish)
		if err = errors.Join(err, left); left == nil {
			record = last // finishing may have found the draft
		}
	}
	if record.Task == "" {
		return err
	}
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	return errors.Join(err, encoder.Encode(record))
}

// meter lets the paid agents reach their models, and counts what they spend. It shares
// the engine's ledger, so neither can start again without the other's numbers.
func (c *config) meter(ledger *budget.Ledger) (*meter.Meter, func() error, error) {
	m, err := meter.New(ledger, c.paid(), &http.Transport{Proxy: nil})
	if err != nil {
		return nil, nil, err
	}
	listener, err := net.Listen("tcp", c.Meter.Listen)
	if err != nil {
		return nil, nil, err
	}
	server := &http.Server{Handler: m, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: time.Minute, MaxHeaderBytes: 64 << 10}
	go func() { _ = server.Serve(listener) }()
	return m, server.Close, nil
}

// again is how long to wait before the next try.
var again = time.Minute

// insist tries until it works or the program is told to end. While it does, the claims
// stay renewed, so nobody else starts on a task that is not over.
func insist(ctx context.Context, finish func() error) error {
	for {
		err := finish()
		if err == nil {
			return nil
		}
		fmt.Fprintln(os.Stderr, "kturbine: trying again:", err)
		select {
		case <-ctx.Done():
			return err
		case <-time.After(again):
		}
	}
}

// show does what publishing does up to the first call that writes. Its error keeps
// the run from counting as accepted.
func show(ctx context.Context, out io.Writer, github *draft.GitHub, workspace string) error {
	w, err := work.Load(workspace)
	if err != nil {
		return err
	}
	body := draft.Body(w)
	if err := github.Text(ctx, w.Repo, body); err != nil {
		return fmt.Errorf("the pull request's text: %w", err)
	}
	patch, err := w.Git(ctx, "diff", "--no-ext-diff", "--no-textconv", w.Base, w.Tree)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "%s\n\n%s\n\n%s\n", w.Title, body, patch); err != nil {
		return err
	}
	return errors.New("shown only, because -draft is not set")
}
