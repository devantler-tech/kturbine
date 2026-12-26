package kagent

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/devantler-tech/kturbine/cascade"
)

type message struct {
	ID    string `json:"messageId"`
	Role  string `json:"role"`
	Parts []part `json:"parts"`
}

// note is the session a lane has started. It is on disk before the message is
// sent, and goes only when kagent has said that the session is over.
type note struct {
	Agent   string  `json:"agent"`
	Run     string  `json:"run"`
	Claim   string  `json:"claim"`
	Task    string  `json:"task,omitempty"`
	Message message `json:"message"`
}

func (c *Client) path(lane string) string { return filepath.Join(c.Notes, lane+".json") }

func (c *Client) save(lane string, n *note) error {
	raw, err := json.Marshal(n)
	if err != nil {
		return err
	}
	draft := c.path(lane) + ".new"
	file, err := os.OpenFile(draft, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("note the session: %w", err)
	}
	_, err = file.Write(raw)
	if err := errors.Join(err, file.Sync(), file.Close()); err != nil {
		return fmt.Errorf("note the session: %w", err)
	}
	if err := os.Rename(draft, c.path(lane)); err != nil {
		return fmt.Errorf("note the session: %w", err)
	}
	return c.sync()
}

// sync makes the directory's own change last through a power cut.
func (c *Client) sync() error {
	dir, err := os.Open(c.Notes)
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

// load returns nil when the lane has no session.
func (c *Client) load(lane string) (*note, error) {
	raw, err := os.ReadFile(c.path(lane))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	n := &note{}
	if err == nil {
		err = json.Unmarshal(raw, n)
	}
	if err == nil && (n.Agent == "" || n.Claim == "" || n.Message.ID == "") {
		err = errors.New("it is incomplete")
	}
	if err != nil {
		return nil, fmt.Errorf("lane %s stays closed, the note of its last session cannot be read: %w", lane, err)
	}
	return n, nil
}

// forget removes the note. While it is there the task is not given back either.
func (c *Client) forget(lane string) error {
	if err := os.Remove(c.path(lane)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("lane %s stays closed: %w: %w", lane, cascade.ErrStillRunning, err)
	}
	return c.sync()
}
