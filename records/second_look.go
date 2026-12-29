package records

import (
	"errors"
	"fmt"
	"math/rand/v2"

	"github.com/devantler-tech/kturbine/cascade"
)

const secondLookSize = 30

// SecondLook samples up to ten kept and ten failed drafts from a complete batch
// of thirty first verdicts. Batches start at one and follow ledger order.
// The batch number seeds the shuffle so a completed batch can be drawn again.
func (b *Book) SecondLook(batch int) ([]string, error) {
	if batch < 1 {
		return nil, errors.New("second look batch must be positive")
	}
	b.mu.Lock()
	defer b.mu.Unlock()

	pending := map[string]bool{} // true after a draft opens, false after its first verdict
	judged := 0
	var kept, failed []string
	for _, l := range b.lines {
		if r := l.Run; r != nil && r.Repeat == "" && r.Outcome == cascade.Accepted && r.Pull != "" {
			if _, known := pending[r.Pull]; !known {
				pending[r.Pull] = true
			}
		}
		v := l.Verdict
		if v == nil || !pending[v.Pull] {
			continue
		}
		if v.Fate != Kept && v.Fate != Repaired && v.Fate != Closed {
			continue
		}
		pending[v.Pull] = false
		judged++
		if cohort := (judged-1)/secondLookSize + 1; cohort != batch {
			continue
		}
		if v.Fate == Kept {
			kept = append(kept, v.Pull)
		} else {
			failed = append(failed, v.Pull)
		}
		if len(kept)+len(failed) == secondLookSize {
			break
		}
	}
	if len(kept)+len(failed) < secondLookSize {
		return nil, fmt.Errorf("second look batch %d needs %d judged drafts", batch, secondLookSize)
	}

	random := rand.New(rand.NewPCG(uint64(batch), 0))
	shuffle := func(pulls []string) {
		random.Shuffle(len(pulls), func(i, j int) { pulls[i], pulls[j] = pulls[j], pulls[i] })
	}
	shuffle(kept)
	shuffle(failed)
	pulls := append(kept[:min(10, len(kept))], failed[:min(10, len(failed))]...)
	shuffle(pulls)
	return pulls[:len(pulls):len(pulls)], nil
}
