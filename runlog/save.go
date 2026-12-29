package runlog

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Each run leaves its record in a store: its transcript, its subagents' transcripts and a short
// report, under runs/<UTC date>/, named after the time the run started
// (transcript-<HHMMSS>.jsonl.gz, transcript-<HHMMSS>/agent-<id>.jsonl.gz and report-<HHMMSS>.md).
//
// Save the record last, once the run has saved its notes and released its lease, so a slow or
// interrupted upload holds neither. The runs that share a store have to start one at a time, so
// that no two of them name a record after the same second. The report is written last: a report
// means the record is whole.
const (
	runsFolder = "/runs/"
	// The store keeps records for this many days by their UTC date, or for
	// fewer when they pass recordBudget first.
	runRetentionDays = 60
	dayLayout        = "2006-01-02"
)

// The notes may share the store's volume, and a full volume stops every
// save of them, so the records together stay under recordBudget bytes. A run
// that would pass it first removes the oldest days' records, then leaves only
// its report.
var recordBudget int64 = 768 << 20

// The record is saved within this time. A stopped run is killed seconds after
// it is told to stop, so it saves only its report, within stoppedRecordTime.
const (
	recordTime        = 2 * time.Minute
	stoppedRecordTime = 5 * time.Second
	// The transcripts are copied within this part of it, so the rest is left to save them and to
	// report what was not copied.
	copyTime = recordTime / 2
	// Copies this old belong to a run that was killed while it saved its record.
	abandonedAfter = time.Hour
)

// scratchName begins the name of the folder with a run's copies.
const scratchName = "run-record."

// unsavedTranscript stands in the report a failed turn saves before its transcript.
const unsavedTranscript = "The run ended before its transcript was saved."

// Store is where the records go. A path starts with / and a folder also ends with it.
type Store interface {
	// MakeFolder makes a folder, or finds it there already.
	MakeFolder(ctx context.Context, folder string) error
	// Write writes one file, or replaces it.
	Write(ctx context.Context, path string, body io.Reader, contentType string) error
	// RemoveFolder removes a folder and all it holds.
	RemoveFolder(ctx context.Context, folder string) error
	// Sizes gives the size of everything below a folder, by its path.
	Sizes(ctx context.Context, folder string) (map[string]int64, error)
}

// Save saves the record of a run that has ended with runErr. When ctx has ended, the run was told
// to stop: it saves what fits in the seconds it has left.
func Save(ctx context.Context, store Store, run *Run, runErr error, notice io.Writer) error {
	run.Started, run.Ended = run.Started.UTC(), run.Ended.UTC()
	run.outcome = outcomeOf(ctx, runErr, run.LeaseLost, run.Failed)
	var recordErrors []error
	if err := saveRecord(ctx, store, run, notice); err != nil {
		recordErrors = append(recordErrors, fmt.Errorf("record the run: %w", err))
	}
	// The summary is useful even if a report or transcript could not be uploaded.
	if err := saveRow(ctx, store, run); err != nil {
		recordErrors = append(recordErrors, fmt.Errorf("record the run's row: %w", err))
	}
	return errors.Join(recordErrors...)
}

// recordFile is a redacted, compressed copy of one transcript, ready to upload.
type recordFile struct {
	path, target string
	size         int64
}

// saveRecord uploads the run's record. A stopped run's record is the report alone.
func saveRecord(ctx context.Context, store Store, run *Run, notice io.Writer) error {
	budget, reportOnly := recordTime, false
	if ctx.Err() != nil {
		budget, reportOnly = stoppedRecordTime, true
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), budget)
	defer cancel()
	removeAbandoned(time.Now())
	scratch, err := os.MkdirTemp("", scratchName)
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	secrets := NewRedactor(append(slices.Clone(run.Secrets), run.Private...)...)

	stamp := run.Started.Format("150405")
	folder := runsFolder + run.Started.Format(dayLayout) + "/"
	for _, collection := range []string{runsFolder, folder} {
		if err := store.MakeFolder(ctx, collection); err != nil {
			return fmt.Errorf("make %s: %w", collection, err)
		}
	}

	report := func(transcript string, subagents int, problems []string) error {
		text := secrets.Text(run.report(transcript, subagents, problems, secrets))
		return store.Write(ctx, folder+"report-"+stamp+".md", strings.NewReader(text), "text/markdown")
	}
	if run.Failed && !reportOnly {
		// The caller may have cancelled the turn. It can then kill this process within
		// seconds, before a long transcript is saved, so a report goes first. The
		// whole report replaces it below, and its failure is the one that counts.
		_ = report("", 0, []string{unsavedTranscript})
	}

	var problems []string
	var files []recordFile
	transcript := ""
	if reportOnly {
		problems = append(problems, "The run was told to stop, so it saved this report and no transcript.")
	} else {
		files, transcript, problems = prepareRecord(ctx, run, folder, stamp, scratch, secrets, notice)
		if problem := roomFor(ctx, store, run.Started, files, notice); problem != "" {
			files, transcript, problems = nil, "", append(problems, problem)
		}
	}
	saved, err := upload(ctx, store, files, folder, folder+"transcript-"+stamp+"/")
	if err != nil {
		return err
	}
	if err := report(transcript, saved, problems); err != nil {
		return fmt.Errorf("save the report: %w", err)
	}
	return nil
}

// removeAbandoned removes the copies of runs that were killed before they could remove them. What
// it can't remove stays for the next run.
func removeAbandoned(now time.Time) {
	entries, err := os.ReadDir(os.TempDir())
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), scratchName) {
			continue
		}
		if info, err := entry.Info(); err == nil && now.Sub(info.ModTime()) > abandonedAfter {
			_ = os.RemoveAll(filepath.Join(os.TempDir(), entry.Name()))
		}
	}
}

// upload saves the transcripts and counts the subagents' among them.
func upload(ctx context.Context, store Store, files []recordFile, folder, subfolder string) (saved int, err error) {
	for _, file := range files {
		subagent := strings.HasPrefix(file.target, subfolder)
		if subagent && saved == 0 {
			if err := store.MakeFolder(ctx, subfolder); err != nil {
				return 0, fmt.Errorf("make the subagents' folder: %w", err)
			}
		}
		if err := uploadFile(ctx, store, file); err != nil {
			return saved, fmt.Errorf("save %s: %w", strings.TrimPrefix(file.target, folder), err)
		}
		if subagent {
			saved++
		}
	}
	return saved, nil
}

func uploadFile(ctx context.Context, store Store, file recordFile) error {
	in, err := os.Open(file.path)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	return store.Write(ctx, file.target, io.NewSectionReader(in, 0, file.size), "application/gzip")
}

// prepareRecord makes the redacted, compressed copies of the run's
// transcripts in scratch. It names the main transcript's file, and what it
// could not prepare within copyTime goes into the report.
func prepareRecord(ctx context.Context, run *Run, folder, stamp, scratch string, secrets Redactor, notice io.Writer) (files []recordFile, transcript string, problems []string) {
	ctx, cancel := context.WithTimeout(ctx, copyTime)
	defer cancel()
	main, subagents, problems := run.locate()
	if main != "" {
		name := "transcript-" + stamp + ".jsonl.gz"
		if file, err := compress(ctx, main, folder+name, scratch, secrets); err != nil {
			_, _ = fmt.Fprintf(notice, "the transcript was not copied: %v\n", err)
			problems = append(problems, "The run's transcript could not be read.")
		} else {
			files, transcript = append(files, file), name
		}
	}
	for _, subagent := range subagents {
		target := folder + "transcript-" + stamp + "/" + subagent.name + ".gz"
		file, err := compress(ctx, subagent.path, target, scratch, secrets)
		if err != nil {
			_, _ = fmt.Fprintf(notice, "a subagent transcript was not copied: %v\n", err)
			problems = append(problems, "A subagent transcript could not be read.")
			continue
		}
		files = append(files, file)
	}
	return files, transcript, problems
}

// untilWriter stops a copy when its context ends.
type untilWriter struct {
	ctx context.Context
	out io.Writer
}

func (w untilWriter) Write(data []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	return w.out.Write(data)
}

// compress writes a redacted, gzipped copy of source into scratch.
func compress(ctx context.Context, source, target, scratch string, secrets Redactor) (recordFile, error) {
	file, err := os.CreateTemp(scratch, "record.")
	if err != nil {
		return recordFile{}, err
	}
	zipped := gzip.NewWriter(file)
	copyErr := secrets.Copy(source, untilWriter{ctx, zipped})
	err = errors.Join(copyErr, zipped.Close())
	info, statErr := file.Stat()
	err = errors.Join(err, statErr, file.Close())
	if err != nil {
		return recordFile{}, err
	}
	return recordFile{path: file.Name(), target: target, size: info.Size()}, nil
}

// roomFor makes room for the files. It returns why they cannot be saved, or "".
func roomFor(ctx context.Context, store Store, now time.Time, files []recordFile, notice io.Writer) string {
	var needed int64
	for _, file := range files {
		needed += file.size
	}
	fits, err := makeRoom(ctx, store, now, needed)
	switch {
	case err != nil:
		_, _ = fmt.Fprintf(notice, "the store's records were not checked: %v\n", err)
		return "The store's records could not be checked for space, so no transcript was saved."
	case !fits:
		return "The store's space for records is full, so no transcript was saved."
	}
	return ""
}

// makeRoom removes each date folder of runs/ more than runRetentionDays
// before the run's own date, then, while the records and needed more bytes
// would pass recordBudget, the oldest date folder before the run's own. It
// says whether needed more bytes now fit. It touches nothing else in runs/,
// and what it cannot read is an error, never room.
func makeRoom(ctx context.Context, store Store, now time.Time, needed int64) (bool, error) {
	sizes, err := store.Sizes(ctx, runsFolder)
	if err != nil {
		return false, err
	}
	days, total := byDay(sizes)
	today := now.UTC().Format(dayLayout)
	cutoff := now.UTC().Truncate(24*time.Hour).AddDate(0, 0, -runRetentionDays).Format(dayLayout)
	names := make([]string, 0, len(days))
	for name := range days {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		if name >= today || (name >= cutoff && total+needed <= recordBudget) {
			break
		}
		if err := store.RemoveFolder(ctx, runsFolder+name+"/"); err != nil {
			return false, fmt.Errorf("remove %s: %w", name, err)
		}
		total -= days[name]
	}
	return total+needed <= recordBudget, nil
}

// byDay adds up the sizes in every date folder of runs/, and in all of runs/.
func byDay(sizes map[string]int64) (days map[string]int64, total int64) {
	days = map[string]int64{}
	for path, size := range sizes {
		total += size
		day, _, inFolder := strings.Cut(strings.TrimPrefix(path, runsFolder), "/")
		if _, err := time.Parse(dayLayout, day); err == nil && inFolder {
			days[day] += size
		}
	}
	return days, total
}

// outcomeOf names how the run ended for its report.
func outcomeOf(ctx context.Context, runErr error, leaseLost, turnFailed bool) string {
	switch {
	case leaseLost:
		return "failed: the run lost its role's memory"
	case runErr == nil && !turnFailed:
		// A stop that came after the run had finished does not change how it
		// ended.
		return "completed"
	case ctx.Err() != nil:
		return "cancelled"
	default:
		return "failed"
	}
}
