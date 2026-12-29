package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/devantler-tech/kturbine/cascade"
)

// All operations must tolerate repetition. After any error another start may
// begin here, including when a previous cleanup was itself interrupted.
type recovery struct {
	lanes        map[string]lane
	endSession   func(context.Context, string) error
	cleanWorkers func(context.Context) error
	left         func() (map[string][]string, error)
	engine       *cascade.Engine
	unfinished   func() []cascade.Record
	release      func() error
}

func (r recovery) finish(ctx context.Context) error {
	// Sessions first: they cost something, and ending them needs neither Docker nor GitHub.
	var running error
	for name := range r.lanes {
		running = errors.Join(running, r.endSession(ctx, name))
	}
	if running != nil {
		return fmt.Errorf("a session is not over: %w", running)
	}
	if err := r.cleanWorkers(ctx); err != nil {
		return fmt.Errorf("old check containers: %w", err)
	}
	left, err := r.left()
	if err != nil {
		return err
	}
	if err := r.engine.Recover(ctx, r.unfinished(), left); err != nil {
		return fmt.Errorf("the last work is not settled: %w", err)
	}
	return r.release()
}
