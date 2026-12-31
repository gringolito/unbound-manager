// Package unbound changes the files in the managed directory and applies them to a running Unbound.
package unbound

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/gringolito/unbound-manager/conf"
)

const (
	// Unbound must be able to read every managed file, whatever the service's umask.
	fileMode = 0o644
	// The copy of the main configuration is read only by the service's own unbound-checkconf.
	checkMode = 0o600

	changeTimeout   = 90 * time.Second
	recoveryTimeout = 30 * time.Second
	pollInterval    = 100 * time.Millisecond

	// Temporary files must not end in ".conf", which the include pattern matches.
	tempSuffix = ".tmp"
)

// Control is what applying a change needs from Unbound's tools.
type Control interface {
	Check(ctx context.Context, path string) error
	Status(ctx context.Context) error
	Reload(ctx context.Context) error
	Flush(ctx context.Context, zone conf.Name) error
}

var errNotWorldReadable = errors.New("not readable by everyone, so Unbound may not be able to read it")

// RejectedError is a change that Unbound didn't take. The previous files are in place.
type RejectedError struct {
	// Output is Unbound's own message, empty when it stopped without answering.
	Output  []string
	Stopped bool
	// Cause is how the stop was noticed.
	Cause error
}

func (e *RejectedError) Error() string {
	if e.Stopped {
		return fmt.Sprintf("unbound stopped after the reload: %v", e.Cause)
	}

	return "unbound rejected the change: " + strings.Join(e.Output, "; ")
}

// RollbackError is a failed change that couldn't be undone. It doesn't unwrap, so it is never
// taken for a change that Unbound rejected with the previous files in place.
type RollbackError struct {
	File   string
	Change error
	Err    error
}

func (e *RollbackError) Error() string {
	return fmt.Sprintf("unbound: roll back %s after %q: %v", e.File, e.Change, e.Err)
}

// Manager owns the managed directory.
type Manager struct {
	root    *os.Root
	dir     string
	config  string
	control Control
	log     *slog.Logger
}

// NewManager opens the managed directory dir. config is Unbound's main configuration file, which
// must include dir. A nil log means slog.Default().
func NewManager(dir, config string, control Control, log *slog.Logger) (*Manager, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("unbound: open the managed directory: %w", err)
	}

	if log == nil {
		log = slog.Default()
	}

	m := &Manager{root: root, dir: dir, config: config, control: control, log: log}

	if _, err := m.checkConfig(nil); err != nil {
		return nil, errors.Join(err, root.Close())
	}

	return m, nil
}

func (m *Manager) Close() error { return m.root.Close() }

// checkConfig returns the main configuration with the managed directory's include replaced by files.
func (m *Manager) checkConfig(files []string) ([]byte, error) {
	main, err := os.ReadFile(m.config)
	if err != nil {
		return nil, fmt.Errorf("unbound: read the configuration: %w", err)
	}

	replaced, err := conf.ReplaceInclude(main, m.dir, files)
	if err != nil {
		return nil, fmt.Errorf("unbound: %s: %w", m.config, err)
	}

	return replaced, nil
}

// files lists the managed files in the order Unbound reads them.
func (m *Manager) files() ([]string, error) {
	entries, err := fs.ReadDir(m.root.FS(), ".")
	if err != nil {
		return nil, fmt.Errorf("unbound: list %s: %w", m.dir, err)
	}

	var names []string

	for _, entry := range entries {
		// The include pattern doesn't match hidden files.
		if name := entry.Name(); strings.HasSuffix(name, ".conf") && !strings.HasPrefix(name, ".") {
			names = append(names, name)
		}
	}

	return names, nil
}

// apply replaces one managed file, has Unbound load it and drops the cached answers for zone. A
// change that Unbound doesn't take is rolled back.
func (m *Manager) apply(ctx context.Context, name string, content []byte, zone conf.Name) error {
	// A dropped connection must not stop a change between the write and the reload.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), changeTimeout)
	defer cancel()

	previous, err := m.root.ReadFile(name)
	existed := err == nil

	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("unbound: read %s: %w", name, err)
	}

	temp, err := m.writeTemp(name, content, fileMode)
	if err != nil {
		return err
	}
	defer m.remove(temp)

	if err := m.check(ctx, name, temp); err != nil {
		return err
	}

	// With Unbound already down, a failed reload would say nothing about this change.
	if err := m.control.Status(ctx); err != nil {
		return fmt.Errorf("unbound: not answering before the change: %w", err)
	}

	if err := m.root.Rename(temp, name); err != nil {
		return fmt.Errorf("unbound: replace %s: %w", name, err)
	}

	err = m.syncDir()
	if err == nil {
		err = m.load(ctx, zone)
	}

	if err == nil {
		return nil
	}

	path := filepath.Join(m.dir, name)

	if rollbackErr := m.rollback(ctx, name, previous, existed, zone); rollbackErr != nil {
		return &RollbackError{File: path, Change: err, Err: rollbackErr}
	}

	return fmt.Errorf("unbound: rolled back %s: %w", path, err)
}

// check validates a copy of the configuration in which temp takes the place of name.
func (m *Manager) check(ctx context.Context, name, temp string) error {
	names, err := m.files()
	if err != nil {
		return err
	}

	// A reload stops Unbound when it can't read a file, and restoring this change wouldn't help if
	// the file were another one.
	for _, n := range names {
		if n == name {
			continue
		}

		if err := m.readableByUnbound(n); err != nil {
			return &UnreadableError{File: filepath.Join(m.dir, n), Err: err}
		}
	}

	if !slices.Contains(names, name) {
		names = append(names, name)
		slices.Sort(names)
	}

	paths := make([]string, len(names))
	for i, n := range names {
		if n == name {
			n = temp
		}

		paths[i] = filepath.Join(m.dir, n)
	}

	config, err := m.checkConfig(paths)
	if err != nil {
		return err
	}

	checkFile, err := m.writeTemp("check", config, checkMode)
	if err != nil {
		return err
	}
	defer m.remove(checkFile)

	err = m.control.Check(ctx, filepath.Join(m.dir, checkFile))

	if failure, ok := errors.AsType[*CommandError](err); ok {
		// Unbound's message should name the real files, not the copies.
		paths := strings.NewReplacer(
			filepath.Join(m.dir, temp), filepath.Join(m.dir, name),
			filepath.Join(m.dir, checkFile), m.config,
		)

		output := make([]string, len(failure.Output))
		for i, line := range failure.Output {
			output[i] = paths.Replace(line)
		}

		return &RejectedError{Output: output}
	}

	if err != nil {
		return fmt.Errorf("unbound: check the change: %w", err)
	}

	return nil
}

func (m *Manager) load(ctx context.Context, zone conf.Name) error {
	err := m.control.Reload(ctx)

	if failure, ok := errors.AsType[*CommandError](err); ok {
		return &RejectedError{Output: failure.Output}
	}

	if err != nil {
		return fmt.Errorf("unbound: reload: %w", err)
	}

	// The reload answers before Unbound reads the files. This waits for it and fails if it exited.
	err = m.control.Status(ctx)
	if _, ok := errors.AsType[*CommandError](err); ok {
		return &RejectedError{Stopped: true, Cause: err}
	}

	if err != nil {
		return fmt.Errorf("unbound: wait for the reload: %w", err)
	}

	if err := m.control.Flush(ctx, zone); err != nil {
		return fmt.Errorf("unbound: flush %s from the cache: %w", zone, err)
	}

	return nil
}

// rollback restores the previous file and has Unbound load it. An Unbound that exited comes back
// only when systemd restarts it.
func (m *Manager) rollback(ctx context.Context, name string, previous []byte, existed bool, zone conf.Name) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recoveryTimeout)
	defer cancel()

	if err := m.restore(name, previous, existed); err != nil {
		return err
	}

	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	for {
		err := m.control.Status(ctx)
		if err == nil {
			break
		}

		select {
		case <-ctx.Done():
			return fmt.Errorf("unbound didn't answer with the previous files: %w", err)
		case <-ticker.C:
		}
	}

	// Reload once only: every reload that stops Unbound counts towards systemd's start limit.
	return m.load(ctx, zone)
}

func (m *Manager) readableByUnbound(name string) error {
	info, err := m.root.Stat(name)
	if err != nil {
		return err
	}

	if info.Mode().Perm()&0o004 == 0 {
		return errNotWorldReadable
	}

	return nil
}

func (m *Manager) restore(name string, previous []byte, existed bool) error {
	if !existed {
		if err := m.root.Remove(name); err != nil {
			return fmt.Errorf("unbound: remove %s: %w", name, err)
		}

		return m.syncDir()
	}

	temp, err := m.writeTemp(name, previous, fileMode)
	if err != nil {
		return err
	}
	defer m.remove(temp)

	if err := m.root.Rename(temp, name); err != nil {
		return fmt.Errorf("unbound: restore %s: %w", name, err)
	}

	return m.syncDir()
}

// writeTemp writes a synced temporary file and returns its name.
func (m *Manager) writeTemp(name string, content []byte, mode fs.FileMode) (string, error) {
	temp := name + "." + rand.Text() + tempSuffix

	file, err := m.root.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return "", fmt.Errorf("unbound: create a temporary file: %w", err)
	}

	err = file.Chmod(mode)
	if err == nil {
		_, err = file.Write(content)
	}

	if err == nil {
		err = file.Sync()
	}

	if err := errors.Join(err, file.Close()); err != nil {
		m.remove(temp)

		return "", fmt.Errorf("unbound: write %s: %w", temp, err)
	}

	return temp, nil
}

// remove deletes a temporary file, which may already have been renamed.
func (m *Manager) remove(name string) {
	if err := m.root.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		m.log.Warn("couldn't remove a temporary file", "file", name, "error", err)
	}
}

func (m *Manager) syncDir() error {
	dir, err := m.root.Open(".")
	if err != nil {
		return fmt.Errorf("unbound: open %s: %w", m.dir, err)
	}

	if err := errors.Join(dir.Sync(), dir.Close()); err != nil {
		return fmt.Errorf("unbound: sync %s: %w", m.dir, err)
	}

	return nil
}
