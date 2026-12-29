package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"
)

// marketAddress is the public list that the daily run reads. It is fixed here, so nothing in a list can change where we read.
const marketAddress = "https://models.dev/api.json"

// marketListLimit is far above the size of the list, and keeps a broken answer from filling the memory.
const marketListLimit = 64 << 20

type marketReport struct {
	// ReadOn is when the list that is in use was read. It stays the same on a day the source fails.
	ReadOn  string         `json:"readOn,omitempty"`
	Models  int            `json:"models"`
	Changes []marketChange `json:"changes"`
	Problem string         `json:"problem,omitempty"`
	marketChoice
}

// updateMarket reads the public list once, keeps it in the file when it is good, and reports what changed and what is worth
// a test. On a bad day the last good list stays as it was. The report says so, and the command ends with an error.
func updateMarket(ctx context.Context, address string, args []string, out io.Writer) error {
	if len(args) != 2 {
		return errors.New("usage: kturbine market-update rules.json catalog.json")
	}
	rules, err := readMarketRules(args[0])
	if err != nil {
		return err
	}
	folder, err := lockMarketFolder(filepath.Dir(args[1]))
	if err != nil {
		return err
	}
	defer func() { _ = folder.Close() }()
	// A run that was killed while saving can leave one unfinished list.
	unsaved := unsavedMarketCatalog(args[1])
	if info, err := os.Lstat(unsaved); err == nil && info.Mode().IsRegular() {
		settings, err := os.Stat(args[0])
		if err != nil {
			return err
		}
		if os.SameFile(info, settings) {
			return fmt.Errorf("%q is reserved for catalog updates. Choose another location for the rules", unsaved)
		}
		if err := os.Remove(unsaved); err != nil {
			return err
		}
	}
	report, last, problem := readMarketDay(ctx, address, args[1], rules)
	if problem != nil {
		if len(last) == 0 {
			return problem
		}
		report.Problem = problem.Error()
		report.marketChoice, err = rules.choose(last)
	}
	return errors.Join(problem, err, json.NewEncoder(out).Encode(report))
}

// readMarketDay returns today's report or, on failure, the last good list and its date.
func readMarketDay(ctx context.Context, address, path string, rules marketRules) (marketReport, map[marketModelID]marketModel, error) {
	report := marketReport{Changes: []marketChange{}}
	last, err := readMarketCatalog(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return report, nil, fmt.Errorf("the last saved catalog needs attention: %w", err)
	default:
		info, err := os.Stat(path)
		if err != nil {
			return report, nil, err
		}
		report.ReadOn, report.Models = info.ModTime().UTC().Format(time.RFC3339), len(last)
	}
	today, err := fetchMarketCatalog(ctx, address)
	if err != nil {
		return report, last, fmt.Errorf("cannot read the models.dev catalog. Check the source and connection, then retry: %w", err)
	}
	changes := compareMarketCatalogs(last, today)
	if last != nil {
		if err := checkMarketJump(last, changes); err != nil {
			return report, last, err
		}
	}
	// A small change can still remove the only model in use.
	choice, err := rules.choose(today)
	if err != nil {
		return report, last, err
	}
	if err := ctx.Err(); err != nil {
		return report, last, err
	}
	savedAt, err := writeMarketCatalog(path, today)
	if err != nil {
		return report, last, fmt.Errorf("cannot save catalog %q. Check the directory and write permissions: %w", path, err)
	}
	if last != nil {
		report.Changes = changes
	}
	report.ReadOn, report.Models = savedAt.UTC().Format(time.RFC3339), len(today)
	report.marketChoice = choice
	return report, nil, nil
}

func fetchMarketCatalog(ctx context.Context, address string) (map[marketModelID]marketModel, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the source answered %d", response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, marketListLimit+1))
	if err != nil {
		return nil, err
	}
	if len(body) > marketListLimit {
		return nil, errors.New("the list is too large")
	}
	models, err := importModelsDev(bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	return indexMarketModels(models)
}

// checkMarketJump refuses a list that is suddenly very different: a fifth of the models is gone, or the prices of half of
// them changed. That is more likely a fault or a new format than the market.
func checkMarketJump(last map[marketModelID]marketModel, changes []marketChange) error {
	missing, prices := 0, 0
	for _, change := range changes {
		if slices.Contains(change.Changes, "missing") {
			missing++
		}
		if slices.Contains(change.Changes, "prices") {
			prices++
		}
	}
	if missing*5 > len(last) || prices*2 > len(last) {
		return fmt.Errorf("the list is suddenly very different: of %d models, %d are gone and %d have another price",
			len(last), missing, prices)
	}
	return nil
}

// lockMarketFolder makes sure that only one run at a time changes the lists in a folder. The lock ends with the process.
func lockMarketFolder(path string) (*os.File, error) {
	folder, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("choose an existing writable directory for the catalog: %w", err)
	}
	if err := syscall.Flock(int(folder.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return nil, errors.Join(fmt.Errorf("another run may be using %s: %w", path, err), folder.Close())
	}
	return folder, nil
}

// unsavedMarketCatalog is where a new list is written before it takes the place of the last one. The name is always the
// same, so a killed run never leaves more than this one file.
func unsavedMarketCatalog(path string) string { return path + ".new" }

// writeMarketCatalog replaces the file in one step and returns the saved file's modification time.
func writeMarketCatalog(path string, catalog map[marketModelID]marketModel) (time.Time, error) {
	models := slices.SortedFunc(maps.Values(catalog), func(a, b marketModel) int {
		return compareMarketModelIDs(a.marketModelID, b.marketModelID)
	})
	file, err := os.OpenFile(unsavedMarketCatalog(path), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return time.Time{}, err
	}
	defer func() { _ = os.Remove(file.Name()) }()
	writeError := errors.Join(json.NewEncoder(file).Encode(models), file.Sync())
	info, statError := file.Stat()
	if err := errors.Join(writeError, statError, file.Close()); err != nil {
		return time.Time{}, err
	}
	return info.ModTime(), os.Rename(file.Name(), path)
}
