package unbound

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/gringolito/unbound-manager/conf"
)

// Long enough for Unbound to check or load a large blocklist.
const commandTimeout = 30 * time.Second

// CommandError is a command that ran and exited with a failure.
type CommandError struct {
	Command string
	Output  []string
}

func (e *CommandError) Error() string {
	return fmt.Sprintf("%s: %s", e.Command, strings.Join(e.Output, "; "))
}

// Commands runs unbound-control and unbound-checkconf.
type Commands struct {
	ControlPath   string
	CheckconfPath string
	// ConfigPath is Unbound's main configuration file, which tells unbound-control where to connect.
	ConfigPath string
}

func (c Commands) Check(ctx context.Context, path string) error {
	return run(ctx, c.CheckconfPath, path)
}

func (c Commands) Status(ctx context.Context) error {
	return run(ctx, c.ControlPath, "-c", c.ConfigPath, "status")
}

func (c Commands) Reload(ctx context.Context) error {
	return run(ctx, c.ControlPath, "-c", c.ConfigPath, "reload_keep_cache")
}

func (c Commands) Flush(ctx context.Context, zone conf.Name) error {
	return run(ctx, c.ControlPath, "-c", c.ConfigPath, "flush_zone", zone.String())
}

func run(ctx context.Context, path string, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, path, args...) //nolint:gosec // no shell; the only request value is a conf.Name
	cmd.WaitDelay = time.Second

	output, err := cmd.CombinedOutput()
	if err == nil {
		return nil
	}

	if exit, ok := errors.AsType[*exec.ExitError](err); ok && exit.Exited() {
		return &CommandError{Command: path, Output: lines(string(output))}
	}

	return fmt.Errorf("unbound: run %s: %w", path, err)
}

func lines(output string) []string {
	var result []string

	for line := range strings.Lines(output) {
		line = strings.TrimSpace(strings.ReplaceAll(line, "\r", " "))
		if line != "" {
			result = append(result, line)
		}
	}

	return result
}
