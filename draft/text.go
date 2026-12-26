package draft

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
)

// Contract checks a body with the portfolio's own pr-body-contract.sh.
func Contract(script string) func(ctx context.Context, repo, body string) error {
	return func(ctx context.Context, repo, body string) error {
		cmd := exec.CommandContext(ctx, "bash", script, "check", "--repo", repo, "--body-file", "-", "--role", "agentic-engineer")
		cmd.Stdin = strings.NewReader(body)
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
		}
		return nil
	}
}
