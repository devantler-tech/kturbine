package records

import "github.com/devantler-tech/kturbine/cascade"

// Delivered finds an earlier live submission even when GitHub's issue view
// has not caught up yet. A closed or repaired draft can need new work.
func (b *Book) Delivered(task string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var pull string
	for _, l := range b.lines {
		if r := l.Run; r != nil && r.Task == task && r.Outcome == cascade.Accepted && r.Repeat == "" && r.Pull != "" {
			pull = r.Pull
		}
		if v := l.Verdict; v != nil && v.Pull == pull && (v.Fate == Closed || v.Fate == Repaired) {
			pull = ""
		}
	}
	return pull
}
