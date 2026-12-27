package checks

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/devantler-tech/kturbine/cascade"
	"github.com/devantler-tech/kturbine/work"
)

// Every task in the list has to be fair: the merged change passes its check, and the code
// before it fails. TASK_LIST names the list.
func TestTheListOfTasks(t *testing.T) {
	list := os.Getenv("TASK_LIST")
	if list == "" {
		t.Skip("TASK_LIST is not set")
	}
	raw, err := os.ReadFile(list)
	if err != nil {
		t.Fatal(err)
	}
	var tasks []struct {
		cascade.Task
		cascade.Repeat
	}
	if err := json.Unmarshal(raw, &tasks); err != nil {
		t.Fatal(err)
	}
	store := &work.Store{Dir: t.TempDir(), URL: func(repo string) string { return "https://github.com/" + repo }}
	gate := &Gate{Docker: "docker", Memory: "12g", CPUs: "4", Label: "kturbine-test"}
	for _, entry := range tasks {
		t.Run(entry.ID, func(t *testing.T) {
			started := time.Now()
			task := entry.Task
			task.Repeat = &entry.Repeat
			merged, err := store.Merged(t.Context(), task)
			if err != nil {
				t.Fatal(err)
			}
			modules := filepath.Join(t.TempDir(), "modules")
			if err := gate.Download(t.Context(), *task.Repeat, merged, modules); err != nil {
				t.Fatal(err)
			}
			task.Repeat.Modules = modules
			for tree, want := range map[string]bool{merged.Tree: true, merged.Base + "^{tree}": false} {
				if passed, said, err := gate.judge(t.Context(), *task.Repeat, merged, tree); err != nil || passed != want {
					t.Errorf("wanted %v: %v\n%s", want, err, said)
				}
			}
			t.Log(time.Since(started).Round(time.Second))
		})
	}
}
