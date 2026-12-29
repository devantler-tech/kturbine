package runlog

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"time"
)

// Each run also leaves one short row in the store, as
// runs/rows/<UTC date>-<HHMMSS>.json. The records are removed after a time,
// the rows never are, so runs can be compared over months.
// Every run has a file of its own: runs that end together need no lock, and a
// broken write costs one row. A row holds names and figures, never text a run
// wrote, so nothing has to be taken out of it.
const (
	rowsFolder = runsFolder + "rows/"
	rowSchema  = "lane-run/v1"
	// The row is a small file and is saved after the report.
	rowTime = 10 * time.Second
)

// row is the file. What a run does not know is left out, never guessed.
type row struct {
	Schema  string    `json:"schema"`
	Agent   string    `json:"agent"`
	Harness string    `json:"harness"`
	Models  []string  `json:"models,omitempty"`
	Efforts []string  `json:"efforts,omitempty"`
	Started time.Time `json:"started"`
	Seconds int64     `json:"seconds"`
	Outcome string    `json:"outcome"`
	Tokens  *Tokens   `json:"tokens,omitempty"`
	Paced   bool      `json:"paced,omitempty"`
}

func (r *Run) row() row {
	return row{
		Schema:  rowSchema,
		Agent:   r.Agent,
		Harness: r.Harness,
		Models:  r.Models,
		Efforts: r.Efforts,
		Started: r.Started.Truncate(time.Second),
		Seconds: int64(r.Ended.Sub(r.Started).Seconds()),
		Outcome: r.outcome,
		Tokens:  r.Tokens,
		Paced:   r.Paced,
	}
}

// saveRow adds the run's row to the store.
func saveRow(ctx context.Context, store Store, run *Run) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rowTime)
	defer cancel()
	row, err := json.Marshal(run.row())
	if err != nil {
		return err
	}
	if err := store.MakeFolder(ctx, rowsFolder); err != nil {
		return fmt.Errorf("make %s: %w", rowsFolder, err)
	}
	target := rowsFolder + run.Started.Format("2006-01-02-150405") + ".json"
	return store.Write(ctx, target, bytes.NewReader(append(row, '\n')), "application/json")
}
