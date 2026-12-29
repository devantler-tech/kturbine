// Package pace reads what a subscription's provider says about its limits, and decides from
// that whether a run may work now or has to leave the rest of the week to later runs.
package pace

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"time"
)

const week = 7 * 24 * time.Hour

// reserveEnds is when the reserve is given up at the latest: what it still holds then
// would be lost at the reset. A lead can be days long, and other work on the plan must
// not go without for that long.
const reserveEnds = 6 * time.Hour

// limitsTime is generous: Codex answers the question about its limits within seconds. One that never
// comes must not hold up the run. The time also covers a refresh of the sign-in, which
// must not be cut off.
var limitsTime = time.Minute

// weekly is the plan's limit for a week: Claude Code gives it that name, Codex
// gives its length.
func (l *Limits) weekly() (Window, bool) {
	if w, ok := l.windows["seven_day"]; ok {
		return w, true
	}
	for _, w := range l.windows {
		if time.Duration(w.Minutes)*time.Minute == week {
			return w, true
		}
	}
	return Window{}, false
}

// Of compares the used share of the week with a straight line that starts
// at the week's start and reaches everything but the reserve lead before its
// reset, and everything in the last hours (reserveEnds). A run may be ahead of that
// line by the slack that is left. The reset is the one the provider names now, so one that comes early
// moves the line. A limit that is missing or cannot be right never holds a run back.
// room is how far the use is below the line, and zero when that is not known.
func Of(limits *Limits, now time.Time, p Week) (ahead bool, room float64, fact string) {
	w, ok := limits.weekly()
	left := w.Resets.Sub(now)
	if !ok || left <= 0 || left > week || w.Used > 100 {
		return false, 0, "Pace: the week's limit could not be read, so the run works"
	}
	passed := min(1, float64(week-left)/float64(week-p.Lead))
	line, slack := (100-p.Reserve)*passed, p.Slack*(1-passed)
	if left <= min(p.Lead, reserveEnds) {
		line = 100 // What the reserve still holds would be lost at the reset.
	}
	ahead = w.Used > line+slack || w.Used >= 100
	decision := "the run works"
	if ahead {
		decision = "the run ends before any work"
	}
	return ahead, line - w.Used, fmt.Sprintf("Pace: %.1f%% of the week's limit used, %.1f%% planned by now and %.1f points of slack, so %s", w.Used, line, slack, decision)
}

// Week is how a schedule spreads a subscription's week over its runs.
type Week struct {
	// Lead is how long before its reset the week is to be used up.
	Lead time.Duration
	// Reserve is the share of the week, in percent, that the runs leave free for other work
	// on the same plan until the lead before its reset, or until reserveEnds before it if the
	// lead is longer.
	Reserve float64
	// Slack is how many percent of the week a run may be ahead of its line at the week's
	// start and still work. It shrinks evenly to nothing at the line's end, so the week still
	// cannot run out early.
	Slack float64
}

// ParseWeek reads the settings of a schedule. The lead is a duration such as "6h". The
// reserve and the slack are percentages, and none when they are empty.
func ParseWeek(lead, reserve, slack string) (p Week, err error) {
	if p.Lead, err = time.ParseDuration(lead); err != nil {
		return Week{}, err
	}
	for share, value := range map[*float64]string{&p.Reserve: reserve, &p.Slack: slack} {
		if value != "" {
			if *share, err = strconv.ParseFloat(value, 64); err != nil {
				return Week{}, err
			}
		}
		if !(*share >= 0 && *share < 100) {
			return Week{}, errors.New("the pace is not valid")
		}
	}
	if p.Lead < 0 || p.Lead >= week {
		return Week{}, errors.New("the pace is not valid")
	}
	return p, nil
}

// Fast says whether a run with this room below its line asks for the model's fast tier,
// which is quicker and uses more of the plan. The setting is how many percent of the week
// the run must be behind. Without one there is no fast tier and nothing to report.
func Fast(setting string, room float64) (fast bool, fact string) {
	if setting == "" {
		return false, ""
	}
	least, err := strconv.ParseFloat(setting, 64)
	switch {
	case err != nil || !(least > 0 && least < 100):
		return false, "Speed: the ordinary tier, because the setting is not valid"
	case room >= least:
		return true, "Speed: the fast tier, because the week is far enough behind its pace"
	}
	return false, "Speed: the ordinary tier"
}

// AskCodex asks an app-server of its own, which starts no thread and
// calls no model. Without an answer the limits stay unknown.
func AskCodex(ctx context.Context, args []string, limits *Limits) {
	ctx, cancel := context.WithTimeout(ctx, limitsTime)
	defer cancel()
	command := exec.CommandContext(ctx, args[0], args[1:]...)
	command.WaitDelay = time.Second
	input, err := command.StdinPipe()
	if err != nil {
		return
	}
	stream, writer := io.Pipe()
	command.Stdout = writer
	if command.Start() != nil {
		return
	}
	waited := make(chan struct{})
	go func() {
		_ = command.Wait()
		_ = writer.Close()
		close(waited)
	}()
	defer func() {
		// It ends by itself once its input does, and has then saved a sign-in
		// it refreshed. The time limit covers one that does not.
		_ = input.Close()
		go func() { _, _ = io.Copy(io.Discard, stream) }()
		<-waited
	}()
	if _, err := io.WriteString(input, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"clientInfo":{"name":"kturbine","version":"1"}}}`+"\n"+
		`{"jsonrpc":"2.0","method":"initialized","params":{}}`+"\n"+`{"jsonrpc":"2.0","id":2,"method":"account/rateLimits/read"}`+"\n"); err != nil {
		return
	}
	frames := bufio.NewScanner(stream)
	frames.Buffer(make([]byte, 64<<10), 16<<20)
	for frames.Scan() {
		var frame struct {
			ID     json.RawMessage
			Method string
			Result json.RawMessage
		}
		if json.Unmarshal(frames.Bytes(), &frame) != nil {
			return
		}
		if frame.Method == "" && string(frame.ID) == "2" {
			limits.ReadCodex(frame.Result)
			return
		}
	}
}
