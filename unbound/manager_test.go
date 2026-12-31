package unbound_test

import (
	"context"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"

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
}

func next(results *[]error) error {
	if len(*results) == 0 {
		return nil
	}

	err := (*results)[0]
	*results = (*results)[1:]

	return err
}

func (c *control) Check(_ context.Context, path string) error {
	data, err := os.ReadFile(path) //nolint:gosec // the manager's own temporary file
	if err != nil {
		return err
	}

	c.checked = append(c.checked, string(data))

	return next(&c.check)
}

func (c *control) Status(context.Context) error { return next(&c.status) }
func (c *control) Reload(context.Context) error { return next(&c.reload) }

func (c *control) Flush(_ context.Context, zone conf.Name) error {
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
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600))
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
			files: map[string]string{"lab.conf": labFile, "broken.conf": "server:\n"},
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

func TestCheckFailureNamesTheRealFiles(t *testing.T) {
	t.Parallel()

	f := setup(t, map[string]string{"lab.conf": labFile})
	f.control.check = []error{&unbound.CommandError{Output: []string{"first line", "second line"}}}

	err := f.manager.CreateStubZone(t.Context(), stubZone(t, "corp.lantern", "192.0.2.2"))

	var rejected *unbound.RejectedError
	require.ErrorAs(t, err, &rejected)
	assert.Equal(t, []string{"first line", "second line"}, rejected.Output)
	assert.False(t, rejected.Stopped)
	assert.Equal(t, map[string]string{"lab.conf": labFile}, f.contents(t))
}

func TestRollback(t *testing.T) {
	t.Parallel()

	down := assert.AnError

	tests := []struct {
		name    string
		control control
		want    *unbound.RejectedError
	}{
		{
			name:    "the reload fails",
			control: control{reload: []error{&unbound.CommandError{Output: []string{"error: reload"}}}},
			want:    &unbound.RejectedError{Output: []string{"error: reload"}},
		},
		{
			name: "Unbound stops and comes back later",
			control: control{
				status: []error{nil, down},
				reload: []error{nil, down, down, down},
			},
			want: &unbound.RejectedError{Stopped: true},
		},
		{name: "the flush fails", control: control{flush: []error{down}}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			for _, files := range []map[string]string{{}, {"stub-zones.conf": labFile}} {
				synctest.Test(t, func(t *testing.T) {
					f := setup(t, files)
					*f.control = tt.control

					err := f.manager.CreateStubZone(t.Context(), stubZone(t, "corp.lantern", "192.0.2.2"))

					if tt.want == nil {
						require.ErrorIs(t, err, down)
					} else {
						var rejected *unbound.RejectedError
						require.ErrorAs(t, err, &rejected)
						assert.Equal(t, tt.want, rejected)
					}

					assert.Equal(t, files, f.contents(t))
					assert.Empty(t, f.control.reload, "reloads until Unbound answers")
				})
			}
		})
	}
}

func TestRollbackGivesUp(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		f := setup(t, map[string]string{"lab.conf": labFile})
		f.control.status = []error{nil, assert.AnError}

		reloads := make([]error, 1000)
		for i := range reloads[1:] {
			reloads[i+1] = assert.AnError
		}

		f.control.reload = reloads

		err := f.manager.CreateStubZone(t.Context(), stubZone(t, "corp.lantern", "192.0.2.2"))

		require.ErrorIs(t, err, assert.AnError)

		var rejected *unbound.RejectedError
		assert.NotErrorAs(t, err, &rejected, "a failed rollback isn't a rejected change")
		assert.Equal(t, map[string]string{"lab.conf": labFile}, f.contents(t))
	})
}

func TestChangeOutlivesTheRequest(t *testing.T) {
	t.Parallel()

	f := setup(t, nil)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	require.NoError(t, f.manager.CreateStubZone(ctx, stubZone(t, "corp.lantern", "192.0.2.2")))
}

func TestNewManagerNeedsTheInclude(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	main := filepath.Join(dir, "unbound.conf")
	require.NoError(t, os.WriteFile(main, []byte("server:\n"), 0o600))

	_, err := unbound.NewManager(dir, main, &control{}, nil)

	assert.ErrorIs(t, err, conf.ErrNoInclude)
}
