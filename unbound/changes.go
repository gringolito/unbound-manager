package unbound

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"regexp"
	"time"

	"github.com/gringolito/unbound-manager/conf"
)

const (
	// The Terraform provider gives up on a request after a minute, queue included. This leaves the
	// rest of that minute for the change itself.
	queueTimeout = 45 * time.Second
	// The change that Unbound hasn't confirmed yet, to undo after the service is killed.
	pendingFile = "pending-change.json"
)

// LongestChange bounds how long a call that changes a setting can take.
const LongestChange = queueTimeout + changeTimeout + recoveryTimeout

// ErrNotStarted is a change that gave up waiting for the ones ahead of it. It wrote nothing.
var ErrNotStarted = errors.New("the change didn't start")

// The names that writeTemp gives, so that no one else's file is removed.
var tempName = regexp.MustCompile(`\.[A-Z2-7]{26}` + regexp.QuoteMeta(tempSuffix) + `$`)

// edit is the new content of one managed file, and the zone whose cached answers it outdates.
type edit struct {
	file    string
	content []byte
	zone    conf.Name
}

type pendingChange struct {
	File     string `json:"file"`
	Zone     string `json:"zone"`
	Existed  bool   `json:"existed"`
	Previous []byte `json:"previous"`
	Written  []byte `json:"written"`
}

type managedFile struct {
	name string
	data []byte
}

// change applies what build makes of the current files. Changes run one at a time, from reading
// those files until Unbound has taken the result.
func (m *Manager) change(ctx context.Context, build func() (edit, error)) error {
	if err := m.waitTurn(ctx); err != nil {
		return err
	}
	defer func() { <-m.turn }()

	// A dropped connection must not stop a change between the write and the reload.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), changeTimeout)
	defer cancel()

	pending, err := m.unfinished()
	if err != nil {
		return err
	}

	if pending != nil {
		// Not wrapped: a failure here says nothing about the new change.
		if err := m.undo(ctx, pending, m.control.Status); err != nil {
			return fmt.Errorf("unbound: undo the unfinished change to %s: %s", pending.File, err.Error())
		}
	}

	e, err := build()
	if err != nil {
		return err
	}

	return m.apply(ctx, e)
}

func (m *Manager) waitTurn(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, queueTimeout)
	defer cancel()

	select {
	case m.turn <- struct{}{}:
		// Both cases can be ready at once, so the client may be gone even so.
		if ctx.Err() == nil {
			return nil
		}

		<-m.turn
	case <-ctx.Done():
	}

	return fmt.Errorf("%w: %w", ErrNotStarted, ctx.Err())
}

// Recover undoes a change that an earlier run of the service didn't finish. Call it before serving
// requests. It fails when the previous file can't be put back. An Unbound that doesn't load that
// file is only logged, and the next change tries again.
func (m *Manager) Recover(ctx context.Context) error {
	if err := m.removeTemps(); err != nil {
		return err
	}

	pending, err := m.unfinished()
	if err != nil || pending == nil {
		return err
	}

	if err := m.restore(pending.File, pending.Previous, pending.Existed); err != nil {
		return fmt.Errorf("unbound: undo the unfinished change to %s: %w", pending.File, err)
	}

	ctx, cancel := context.WithTimeout(ctx, recoveryTimeout)
	defer cancel()

	if err := m.confirm(ctx, pending, m.waitForUnbound); err != nil {
		m.log.ErrorContext(ctx, "put the previous file back, but Unbound didn't load it; the next change tries again",
			"file", pending.File, "error", err)

		return nil
	}

	m.log.WarnContext(ctx, "undid a change that the service didn't finish", "file", pending.File)

	return nil
}

func (m *Manager) removeTemps() error {
	entries, err := fs.ReadDir(m.root.FS(), ".")
	if err != nil {
		return fmt.Errorf("unbound: list %s: %w", m.dir, err)
	}

	for _, entry := range entries {
		if tempName.MatchString(entry.Name()) {
			m.remove(entry.Name())
		}
	}

	return nil
}

// unfinished returns the change to undo, or nil. A file edited by hand since then is kept.
func (m *Manager) unfinished() (*pendingChange, error) {
	data, err := m.root.ReadFile(pendingFile)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}

	if err != nil {
		return nil, fmt.Errorf("unbound: read %s: %w", pendingFile, err)
	}

	var p pendingChange
	if err := json.Unmarshal(data, &p); err != nil {
		return nil, fmt.Errorf("unbound: parse %s: %w", filepath.Join(m.dir, pendingFile), err)
	}

	current, err := m.root.ReadFile(p.File)
	exists := err == nil

	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("unbound: read %s: %w", p.File, err)
	}

	switch {
	case !exists && !p.Existed,
		exists && bytes.Equal(current, p.Written),
		exists && p.Existed && bytes.Equal(current, p.Previous):
		return &p, nil
	}

	m.log.Warn("kept a file edited since a change that didn't finish", "file", p.File)

	return nil, m.clearPending()
}

func (m *Manager) undo(ctx context.Context, p *pendingChange, ready func(context.Context) error) error {
	if err := m.restore(p.File, p.Previous, p.Existed); err != nil {
		return err
	}

	return m.confirm(ctx, p, ready)
}

func (m *Manager) confirm(ctx context.Context, p *pendingChange, ready func(context.Context) error) error {
	// A change to a setting outside any zone has no cached answers to drop.
	var zone conf.Name

	if p.Zone != "" {
		var err error
		if zone, err = conf.ParseName(p.Zone); err != nil {
			return fmt.Errorf("unbound: zone in %s: %w", pendingFile, err)
		}
	}

	if err := ready(ctx); err != nil {
		return err
	}

	// Reload once only: every reload that stops Unbound counts towards systemd's start limit.
	if err := m.load(ctx, zone); err != nil {
		return err
	}

	return m.clearPending()
}

// waitForUnbound returns once Unbound answers. An Unbound that exited comes back only when systemd
// restarts it.
func (m *Manager) waitForUnbound(ctx context.Context) error {
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	for {
		err := m.control.Status(ctx)
		if err == nil {
			return nil
		}

		select {
		case <-ctx.Done():
			return fmt.Errorf("unbound didn't answer with the previous files: %w", err)
		case <-ticker.C:
		}
	}
}

func (m *Manager) writePending(p *pendingChange) error {
	data, err := json.Marshal(p)
	if err != nil {
		return fmt.Errorf("unbound: encode %s: %w", pendingFile, err)
	}

	temp, err := m.writeTemp(pendingFile, data, checkMode)
	if err != nil {
		return err
	}
	defer m.remove(temp)

	if err := m.root.Rename(temp, pendingFile); err != nil {
		return fmt.Errorf("unbound: replace %s: %w", pendingFile, err)
	}

	return m.syncDir()
}

func (m *Manager) clearPending() error {
	if err := m.root.Remove(pendingFile); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("unbound: remove %s: %w", pendingFile, err)
	}

	m.hold(nil)

	return m.syncDir()
}

// hold makes reads answer with p's previous file, as long as the file holds what p wrote.
func (m *Manager) hold(p *pendingChange) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.held = p
}

// confirmedFiles returns the managed files as Unbound last took them, so that a change doesn't show
// before Unbound has confirmed it.
func (m *Manager) confirmedFiles() ([]managedFile, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	names, err := m.files()
	if err != nil {
		return nil, err
	}

	files := make([]managedFile, len(names))

	for i, name := range names {
		data, err := m.root.ReadFile(name)
		if err != nil {
			return nil, &UnreadableError{File: filepath.Join(m.dir, name), Err: err}
		}

		// A file that the change creates had no content, so it reads as empty.
		if m.held != nil && m.held.File == name && bytes.Equal(data, m.held.Written) {
			data = m.held.Previous
		}

		files[i] = managedFile{name: name, data: data}
	}

	return files, nil
}
