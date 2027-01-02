package unbound_test

import (
	"cmp"
	"context"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/gringolito/unbound-manager/conf"
	"github.com/gringolito/unbound-manager/unbound"
)

// control is a fake for the failures that a real Unbound can't produce on demand. Each slice holds
// the results of successive calls; once it runs out, calls succeed.
type control struct {
	check, status, reload, flush []error
	flushed                      []string
	checked                      []string
	checkedPaths                 []string
	reloads                      int
}

func next(results *[]error) error {
	if len(*results) == 0 {
		return nil
	}

	err := (*results)[0]
	*results = (*results)[1:]

	return err
}

// Every method fails on a finished context, as running a command would.
func (c *control) Check(ctx context.Context, path string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}

	c.checkedPaths = append(c.checkedPaths, path)

	data, err := os.ReadFile(path) //nolint:gosec // the manager's own temporary file
	if err != nil {
		return err
	}

	c.checked = append(c.checked, string(data))

	return next(&c.check)
}

func (c *control) Status(ctx context.Context) error {
	return cmp.Or(ctx.Err(), next(&c.status))
}

func (c *control) Reload(ctx context.Context) error {
	c.reloads++
	return cmp.Or(ctx.Err(), next(&c.reload))
}

func (c *control) Flush(ctx context.Context, zone conf.Name) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}

	c.flushed = append(c.flushed, zone.String())

	return next(&c.flush)
}

const labFile = "# by hand\nstub-zone:\n  name: lab.lantern\n  stub-addr: 192.0.2.1\n"

type fixture struct {
	manager *unbound.Manager
	control *control
	dir     string
}

func setup(t *testing.T, files map[string]string) fixture {
	t.Helper()

	base := t.TempDir()
	dir := filepath.Join(base, "managed.d")
	require.NoError(t, os.Mkdir(dir, 0o750))

	main := filepath.Join(base, "unbound.conf")
	require.NoError(t, os.WriteFile(main, []byte("include-toplevel: \""+dir+"/*.conf\"\n"), 0o600))

	for name, content := range files {
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
		require.NoError(t, os.Chmod(path, 0o644)) //nolint:gosec // as Unbound needs it
	}

	c := &control{}
	m, err := unbound.NewManager(dir, main, c, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, m.Close()) })

	return fixture{manager: m, control: c, dir: dir}
}

// contents returns every file in the managed directory, temporary files included.
func (f fixture) contents(t *testing.T) map[string]string {
	t.Helper()

	entries, err := os.ReadDir(f.dir)
	require.NoError(t, err)

	files := map[string]string{}

	for _, entry := range entries {
		data, err := os.ReadFile(filepath.Join(f.dir, entry.Name()))
		require.NoError(t, err)

		files[entry.Name()] = string(data)
	}

	return files
}

func stubZone(t *testing.T, name, address string) conf.StubZone {
	t.Helper()

	n, err := conf.ParseName(name)
	require.NoError(t, err)
	a, err := conf.ParseAddress(address)
	require.NoError(t, err)

	return conf.StubZone{Name: n, Addresses: []conf.Address{a}}
}

const written = "# Written by unbound-manager. A change through the API rewrites this file.\n"

func TestCreateStubZone(t *testing.T) {
	t.Parallel()

	f := setup(t, map[string]string{"lab.conf": labFile})

	require.NoError(t, f.manager.CreateStubZone(t.Context(), stubZone(t, "corp.lantern", "192.0.2.2")))

	assert.Equal(t, map[string]string{
		"lab.conf":        labFile,
		"stub-zones.conf": written + "stub-zone:\n  name: \"corp.lantern\"\n  stub-addr: 192.0.2.2\n",
	}, f.contents(t))
	info, err := os.Stat(filepath.Join(f.dir, "stub-zones.conf"))
	require.NoError(t, err)
	assert.Equal(t, fs.FileMode(0o644), info.Mode().Perm())
	assert.Equal(t, []string{"corp.lantern"}, f.control.flushed)
	require.Len(t, f.control.checkedPaths, 1)
	assert.Equal(t, f.dir, filepath.Dir(f.control.checkedPaths[0]), "writes only to its own directory")
	require.Len(t, f.control.checked, 1)
	assert.Regexp(t, `^include-toplevel: "`+f.dir+`/lab.conf" include-toplevel: "`+f.dir+
		`/stub-zones.conf.[A-Z0-9]+.tmp"\n$`, f.control.checked[0])
}

func TestChangesRewriteTheFileThatHoldsTheZone(t *testing.T) {
	t.Parallel()

	f := setup(t, map[string]string{"lab.conf": labFile})

	require.NoError(t, f.manager.UpdateStubZone(t.Context(), stubZone(t, "lab.lantern", "192.0.2.9")))
	assert.Equal(t, map[string]string{
		"lab.conf": written + "stub-zone:\n  name: \"lab.lantern\"\n  stub-addr: 192.0.2.9\n",
	}, f.contents(t))

	require.NoError(t, f.manager.DeleteStubZone(t.Context(), stubZone(t, "lab.lantern", "192.0.2.9").Name))
	assert.Equal(t, map[string]string{"lab.conf": written}, f.contents(t))
}

func TestChangesThatNeverReachUnbound(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		files  map[string]string
		change func(*testing.T, fixture) error
		check  func(*testing.T, fixture, error)
	}{
		{
			name:  "create an existing zone",
			files: map[string]string{"lab.conf": labFile},
			change: func(t *testing.T, f fixture) error {
				return f.manager.CreateStubZone(t.Context(), stubZone(t, "LAB.lantern.", "192.0.2.2"))
			},
			check: func(t *testing.T, f fixture, err error) {
				var exists *unbound.ExistsError
				require.ErrorAs(t, err, &exists)
				assert.Equal(t, filepath.Join(f.dir, "lab.conf"), exists.File)
			},
		},
		{
			name: "update a missing zone",
			change: func(t *testing.T, f fixture) error {
				return f.manager.UpdateStubZone(t.Context(), stubZone(t, "lab.lantern", "192.0.2.2"))
			},
			check: func(t *testing.T, _ fixture, err error) { assert.ErrorIs(t, err, unbound.ErrNotFound) },
		},
		{
			name: "delete a missing zone",
			change: func(t *testing.T, f fixture) error {
				return f.manager.DeleteStubZone(t.Context(), stubZone(t, "lab.lantern", "192.0.2.2").Name)
			},
			check: func(t *testing.T, _ fixture, err error) { assert.ErrorIs(t, err, unbound.ErrNotFound) },
		},
		{
			name:  "a file that can't be parsed",
			files: map[string]string{"lab.conf": labFile, "broken.conf": "server:\n  verbosity: 1\n"},
			change: func(t *testing.T, f fixture) error {
				return f.manager.CreateStubZone(t.Context(), stubZone(t, "corp.lantern", "192.0.2.2"))
			},
			check: func(t *testing.T, f fixture, err error) {
				var unreadable *unbound.UnreadableError
				require.ErrorAs(t, err, &unreadable)
				assert.Equal(t, filepath.Join(f.dir, "broken.conf"), unreadable.File)
			},
		},
		{
			name:  "a zone declared in two files",
			files: map[string]string{"a.conf": labFile, "b.conf": labFile},
			change: func(_ *testing.T, f fixture) error {
				_, err := f.manager.StubZones()
				return err
			},
			check: func(t *testing.T, f fixture, err error) {
				var unreadable *unbound.UnreadableError
				require.ErrorAs(t, err, &unreadable)
				assert.Equal(t, filepath.Join(f.dir, "b.conf"), unreadable.File)
			},
		},
		{
			name:  "Unbound already down",
			files: map[string]string{"lab.conf": labFile},
			change: func(t *testing.T, f fixture) error {
				f.control.status = []error{assert.AnError}
				return f.manager.CreateStubZone(t.Context(), stubZone(t, "corp.lantern", "192.0.2.2"))
			},
			check: func(t *testing.T, _ fixture, err error) {
				require.ErrorIs(t, err, assert.AnError)

				var rejected *unbound.RejectedError
				assert.NotErrorAs(t, err, &rejected)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			f := setup(t, tt.files)
			before := f.contents(t)

			tt.check(t, f, tt.change(t, f))

			assert.Equal(t, before, f.contents(t))
			assert.Empty(t, f.control.flushed)
		})
	}
}

const twoZones = "stub-zone:\n  name: a.lantern\n  stub-addr: 192.0.2.1\n" +
	"stub-zone:\n  name: b.lantern\n  stub-addr: 192.0.2.2\n"

func rendered(zones ...string) string {
	text := written

	for _, zone := range zones {
		name, address, _ := strings.Cut(zone, " ")
		text += "stub-zone:\n  name: \"" + name + "\"\n  stub-addr: " + address + "\n"
	}

	return text
}

func TestChangesKeepTheOtherZones(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		change func(*testing.T, fixture) error
		want   string
	}{
		{
			name: "create",
			change: func(t *testing.T, f fixture) error {
				return f.manager.CreateStubZone(t.Context(), stubZone(t, "c.lantern", "192.0.2.3"))
			},
			want: rendered("a.lantern 192.0.2.1", "b.lantern 192.0.2.2", "c.lantern 192.0.2.3"),
		},
		{
			name: "update",
			change: func(t *testing.T, f fixture) error {
				return f.manager.UpdateStubZone(t.Context(), stubZone(t, "b.lantern", "192.0.2.9"))
			},
			want: rendered("a.lantern 192.0.2.1", "b.lantern 192.0.2.9"),
		},
		{
			name: "delete",
			change: func(t *testing.T, f fixture) error {
				return f.manager.DeleteStubZone(t.Context(), stubZone(t, "b.lantern", "192.0.2.2").Name)
			},
			want: rendered("a.lantern 192.0.2.1"),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			f := setup(t, map[string]string{"lab.conf": labFile, "stub-zones.conf": twoZones})

			require.NoError(t, tt.change(t, f))

			assert.Equal(t, map[string]string{"lab.conf": labFile, "stub-zones.conf": tt.want}, f.contents(t))
		})
	}
}

func TestReads(t *testing.T) {
	t.Parallel()

	f := setup(t, map[string]string{"lab.conf": labFile, "stub-zones.conf": twoZones, ".hidden.conf": "server:\n  verbosity: 1\n"})

	zones, err := f.manager.StubZones()
	require.NoError(t, err)
	assert.Equal(t, []conf.StubZone{
		stubZone(t, "lab.lantern", "192.0.2.1"),
		stubZone(t, "a.lantern", "192.0.2.1"),
		stubZone(t, "b.lantern", "192.0.2.2"),
	}, zones)

	zone, err := f.manager.FindStubZone(stubZone(t, "b.lantern", "192.0.2.2").Name)
	require.NoError(t, err)
	assert.Equal(t, stubZone(t, "b.lantern", "192.0.2.2"), zone)
}

func TestSymlinkOutOfTheDirectory(t *testing.T) {
	t.Parallel()

	f := setup(t, nil)
	outside := filepath.Join(t.TempDir(), "outside.conf")
	require.NoError(t, os.WriteFile(outside, []byte(labFile), 0o600))
	require.NoError(t, os.Symlink(outside, filepath.Join(f.dir, "link.conf")))

	_, err := f.manager.StubZones()

	var unreadable *unbound.UnreadableError
	require.ErrorAs(t, err, &unreadable)
	assert.Equal(t, filepath.Join(f.dir, "link.conf"), unreadable.File)
}

func TestFileUnboundCannotReadStopsChanges(t *testing.T) {
	t.Parallel()

	f := setup(t, map[string]string{"lab.conf": labFile})
	require.NoError(t, os.Chmod(filepath.Join(f.dir, "lab.conf"), 0o640)) //nolint:gosec // the mode under test

	err := f.manager.CreateStubZone(t.Context(), stubZone(t, "corp.lantern", "192.0.2.2"))

	var unreadable *unbound.UnreadableError
	require.ErrorAs(t, err, &unreadable)
	assert.Equal(t, filepath.Join(f.dir, "lab.conf"), unreadable.File)
	assert.Equal(t, map[string]string{"lab.conf": labFile}, f.contents(t))
	assert.Zero(t, f.control.reloads)
}

// checkFailure answers like unbound-checkconf, naming the files it was given.
type checkFailure struct{ control }

func (c *checkFailure) Check(_ context.Context, path string) error {
	config, err := os.ReadFile(path) //nolint:gosec // the manager's own temporary file
	if err != nil {
		return err
	}

	temp := regexp.MustCompile(`[^"]+\.tmp`).FindString(string(config))

	return &unbound.CommandError{Output: []string{temp + ":2: error: bad", path + ":1: error: worse"}}
}

func TestCheckFailureNamesTheRealFiles(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	main := filepath.Join(t.TempDir(), "unbound.conf")
	require.NoError(t, os.WriteFile(main, []byte("include-toplevel: \""+dir+"/*.conf\"\n"), 0o600))

	m, err := unbound.NewManager(dir, main, &checkFailure{}, nil)
	require.NoError(t, err)

	err = m.CreateStubZone(t.Context(), stubZone(t, "corp.lantern", "192.0.2.2"))

	var rejected *unbound.RejectedError
	require.ErrorAs(t, err, &rejected)
	assert.Equal(t, []string{
		filepath.Join(dir, "stub-zones.conf") + ":2: error: bad",
		main + ":1: error: worse",
	}, rejected.Output)
	assert.False(t, rejected.Stopped)

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Empty(t, entries)
}

// down is what unbound-control reports when Unbound isn't running.
var down = &unbound.CommandError{Command: "unbound-control", Output: []string{"error: connect: Connection refused"}}

func TestRollback(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		control control
		want    func(*testing.T, error)
		reloads int
		flushes int
	}{
		{
			name:    "the reload fails",
			control: control{reload: []error{&unbound.CommandError{Output: []string{"error: reload"}}}},
			want: func(t *testing.T, err error) {
				var rejected *unbound.RejectedError
				require.ErrorAs(t, err, &rejected)
				assert.Equal(t, []string{"error: reload"}, rejected.Output)
				assert.False(t, rejected.Stopped)
			},
			reloads: 2,
			flushes: 1,
		},
		{
			name:    "Unbound stops and comes back later",
			control: control{status: []error{nil, down, down, down}},
			want: func(t *testing.T, err error) {
				var rejected *unbound.RejectedError
				require.ErrorAs(t, err, &rejected)
				assert.Empty(t, rejected.Output)
				assert.True(t, rejected.Stopped)
				assert.Equal(t, down, rejected.Cause)
				require.ErrorContains(t, err, "stub-zones.conf")
			},
			reloads: 2,
			flushes: 1,
		},
		{
			name:    "Unbound is too slow to answer",
			control: control{status: []error{nil, context.DeadlineExceeded}},
			want: func(t *testing.T, err error) {
				require.ErrorIs(t, err, context.DeadlineExceeded)

				var rejected *unbound.RejectedError
				assert.NotErrorAs(t, err, &rejected, "nothing says that Unbound stopped")
			},
			reloads: 2,
			flushes: 1,
		},
		{
			name:    "the flush fails",
			control: control{flush: []error{assert.AnError}},
			want:    func(t *testing.T, err error) { require.ErrorIs(t, err, assert.AnError) },
			reloads: 2,
			flushes: 2,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			for _, files := range []map[string]string{{}, {"stub-zones.conf": labFile}} {
				synctest.Test(t, func(t *testing.T) {
					f := setup(t, files)
					*f.control = tt.control

					err := f.manager.CreateStubZone(t.Context(), stubZone(t, "corp.lantern", "192.0.2.2"))

					tt.want(t, err)
					assert.Equal(t, files, f.contents(t))
					assert.Equal(t, tt.reloads, f.control.reloads)
					assert.Len(t, f.control.flushed, tt.flushes)
				})
			}
		})
	}
}

func TestFailedRollbackIsNotARejectedChange(t *testing.T) {
	t.Parallel()

	stays := make([]error, 1000)
	for i := range stays {
		stays[i] = down
	}

	tests := []struct {
		name    string
		control control
		reloads int
	}{
		{name: "Unbound stays down", control: control{status: append([]error{nil}, stays...)}, reloads: 1},
		{name: "it stops again with the previous files", control: control{status: []error{nil, down, nil, down}}, reloads: 2},
		{name: "the previous files are refused too", control: control{reload: []error{down, down}}, reloads: 2},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				f := setup(t, map[string]string{"lab.conf": labFile})
				*f.control = tt.control

				err := f.manager.CreateStubZone(t.Context(), stubZone(t, "corp.lantern", "192.0.2.2"))

				var rejected *unbound.RejectedError

				require.ErrorContains(t, err, "roll back "+filepath.Join(f.dir, "stub-zones.conf"))
				assert.NotErrorAs(t, err, &rejected)
				assert.Equal(t, tt.reloads, f.control.reloads)
				// The change stays recorded, so that the next one has Unbound load the previous files.
				files := f.contents(t)
				assert.Contains(t, files, "pending-change.json")
				delete(files, "pending-change.json")
				assert.Equal(t, map[string]string{"lab.conf": labFile}, files)
			})
		})
	}
}

// afterReload replaces what Status does after the first reload.
type afterReload struct {
	control
	status func(ctx context.Context, call int) error
	calls  int
}

func (c *afterReload) Status(ctx context.Context) error {
	if c.reloads == 0 {
		return ctx.Err()
	}

	c.calls++

	return c.status(ctx, c.calls)
}

func TestSlowRollback(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		status func(ctx context.Context, call int) error
		want   func(*testing.T, error)
	}{
		{
			name: "the change runs out of time",
			status: func(ctx context.Context, call int) error {
				if call == 1 {
					<-ctx.Done()
				}

				return ctx.Err()
			},
			want: func(t *testing.T, err error) { require.ErrorIs(t, err, context.DeadlineExceeded) },
		},
		{
			name: "Unbound loads slowly after stopping",
			status: func(ctx context.Context, call int) error {
				if call == 1 {
					return down
				}

				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(25 * time.Second):
					return nil
				}
			},
			want: func(t *testing.T, err error) {
				var rejected *unbound.RejectedError
				require.ErrorAs(t, err, &rejected)
				assert.True(t, rejected.Stopped)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				dir := t.TempDir()
				main := filepath.Join(t.TempDir(), "unbound.conf")
				require.NoError(t, os.WriteFile(main, []byte("include-toplevel: \""+dir+"/*.conf\"\n"), 0o600))

				c := &afterReload{status: tt.status}
				m, err := unbound.NewManager(dir, main, c, slog.New(slog.DiscardHandler))
				require.NoError(t, err)

				tt.want(t, m.CreateStubZone(t.Context(), stubZone(t, "corp.lantern", "192.0.2.2")))
				assert.Equal(t, 2, c.reloads, "the previous files were loaded again")
			})
		})
	}
}

func TestChangeOutlivesTheRequest(t *testing.T) {
	t.Parallel()

	f := setup(t, nil)
	ctx, cancel := context.WithCancel(t.Context())
	m := manage(t, f, &hooked{onReload: func(int) { cancel() }})

	require.NoError(t, m.CreateStubZone(ctx, stubZone(t, "corp.lantern", "192.0.2.2")))
	require.ErrorIs(t, ctx.Err(), context.Canceled, "the client went away during the change")
}

func TestKilledCommandIsNotAMessageFromUnbound(t *testing.T) {
	t.Parallel()

	script := filepath.Join(t.TempDir(), "checkconf")
	require.NoError(t, os.WriteFile(script, []byte("#!/bin/sh\nkill -9 $$\n"), 0o700)) //nolint:gosec // run below

	err := unbound.Commands{CheckconfPath: script}.Check(t.Context(), "unused")

	require.Error(t, err)

	var failure *unbound.CommandError
	assert.NotErrorAs(t, err, &failure)
}

func TestNewManagerNeedsTheInclude(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	main := filepath.Join(dir, "unbound.conf")
	require.NoError(t, os.WriteFile(main, []byte("server:\n"), 0o600))

	_, err := unbound.NewManager(dir, main, &control{}, nil)

	assert.ErrorIs(t, err, conf.ErrNoInclude)
}
