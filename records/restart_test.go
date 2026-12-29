package records

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/devantler-tech/kturbine/cascade"
)

func TestRestartDuringVerdict(t *testing.T) {
	for _, fault := range []string{"read only", "torn line", "complete before exit"} {
		t.Run(fault, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "records")
			open := func() *Book {
				b, err := Open(path)
				if err != nil {
					t.Fatal(err)
				}
				return b
			}
			b := open()
			v := Verdict{Pull: "o/r#2", Time: time.Unix(1, 0), Fate: Kept}
			if err := b.Add(cascade.Record{Task: "o/r#1", Outcome: cascade.Accepted, Pull: v.Pull}); err != nil {
				t.Fatal(err)
			}
			switch fault {
			case "read only":
				if err := b.Close(); err != nil {
					t.Fatal(err)
				}
				var err error
				b.file, err = os.Open(path)
				if err != nil {
					t.Fatal(err)
				}
				if b.Judge(v) == nil {
					t.Fatal("counted an unwritten verdict")
				}
			case "torn line":
				if _, err := b.file.WriteString(`{"verdict":{"time":`); err != nil {
					t.Fatal(err)
				}
			case "complete before exit":
				if err := b.Judge(v); err != nil {
					t.Fatal(err)
				}
			}
			if err := b.Close(); err != nil {
				t.Fatal(err)
			}
			b = open()
			wait := b.Waiting()
			if len(wait) != 1 || wait[0].Pull != v.Pull || wait[0].Kept != (fault == "complete before exit") {
				t.Fatalf("wrong pending verdict: %v", wait)
			}
			if !wait[0].Kept {
				if err := b.Judge(v); err != nil {
					t.Fatal(err)
				}
			}
			if b.Judge(v) == nil {
				t.Fatal("replayed the first look")
			}
			v.Time, v.Fate = time.Unix(2, 0), Repaired
			if err := errors.Join(b.Judge(v), b.Close()); err != nil {
				t.Fatal(err)
			}
			b = open()
			if len(b.Waiting()) != 0 || b.Judge(v) == nil {
				t.Fatal("replayed the final look")
			}
			if err := b.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
