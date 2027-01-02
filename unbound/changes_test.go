package unbound_test

import (
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/gringolito/unbound-manager/conf"
	"github.com/gringolito/unbound-manager/unbound"
)

type hooked struct {
	control
	onStatus func()
	onReload func(call int)
	onFlush  func()
}

func (c *hooked) Status(ctx context.Context) error {
	if c.onStatus != nil {
		c.onStatus()
	}

	return c.control.Status(ctx)
}

func (c *hooked) Reload(ctx context.Context) error {
	err := c.control.Reload(ctx)
	if c.onReload != nil {
		c.onReload(c.reloads)
	}

	return err
}

func (c *hooked) Flush(ctx context.Context, zone conf.Name) error {
	if c.onFlush != nil {
		c.onFlush()
	}

	return c.control.Flush(ctx, zone)
}

func manage(t *testing.T, f fixture, c unbound.Control) *unbound.Manager {
	t.Helper()

	main := filepath.Join(filepath.Dir(f.dir), "unbound.conf")
	m, err := unbound.NewManager(f.dir, main, c, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, m.Close()) })

	return m
}

func names(t *testing.T, m *unbound.Manager) []string {
	t.Helper()

	zones, err := m.StubZones()
	assert.NoError(t, err) //nolint:testifylint // require can't stop a test from another goroutine

	result := make([]string, 0, len(zones))
	for _, zone := range zones {
		result = append(result, zone.Name.String()+" "+zone.Addresses[0].String())
	}

	slices.Sort(result)

	return result
}

func TestSimultaneousChangesAllTakeEffect(t *testing.T) {
	t.Parallel()

	f := setup(t, nil)
	errs := make([]error, 10)
	want := make([]string, len(errs))

	var wg sync.WaitGroup

	for i := range errs {
		zone := stubZone(t, fmt.Sprintf("z%d.lantern", i), "192.0.2.1")
		want[i] = zone.Name.String() + " 192.0.2.1"

		wg.Go(func() { errs[i] = f.manager.CreateStubZone(t.Context(), zone) })
	}

	wg.Wait()

	assert.Equal(t, make([]error, len(errs)), errs)
	assert.Equal(t, want, names(t, f.manager))
}

func TestSimultaneousCreatesOfOneZone(t *testing.T) {
	t.Parallel()

	f := setup(t, nil)
	zone := stubZone(t, "corp.lantern", "192.0.2.1")
	errs := make([]error, 10)

	var wg sync.WaitGroup

	for i := range errs {
		wg.Go(func() { errs[i] = f.manager.CreateStubZone(t.Context(), zone) })
	}

	wg.Wait()

	created := 0

	for _, err := range errs {
		if err == nil {
			created++
			continue
		}

		var exists *unbound.ExistsError
		require.ErrorAs(t, err, &exists)
	}

	assert.Equal(t, 1, created)
	assert.Equal(t, []string{"corp.lantern 192.0.2.1"}, names(t, f.manager))
}

func TestChangesThatDoNotGetATurn(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		leave func(cancel context.CancelFunc)
		after time.Duration
		cause error
	}{
		{name: "waits too long", leave: func(context.CancelFunc) {}, after: 45 * time.Second, cause: context.DeadlineExceeded},
		{
			name:  "the client goes away",
			leave: func(cancel context.CancelFunc) { time.Sleep(time.Second); cancel() },
			after: time.Second,
			cause: context.Canceled,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				f := setup(t, nil)
				release := make(chan struct{})
				c := &hooked{onReload: func(int) { <-release }}
				m := manage(t, f, c)
				first := make(chan error)
				a := stubZone(t, "a.lantern", "192.0.2.1")

				go func() { first <- m.CreateStubZone(t.Context(), a) }()

				synctest.Wait()

				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()

				go tt.leave(cancel)

				start := time.Now()
				err := m.CreateStubZone(ctx, stubZone(t, "b.lantern", "192.0.2.2"))

				require.ErrorIs(t, err, unbound.ErrNotStarted)
				require.ErrorIs(t, err, tt.cause)
				assert.Equal(t, tt.after, time.Since(start))

				close(release)
				require.NoError(t, <-first)
				assert.Len(t, c.checked, 1)
				assert.Equal(t, []string{"a.lantern 192.0.2.1"}, names(t, m))
			})
		})
	}
}

func TestChangeWhoseClientHasAlreadyGone(t *testing.T) {
	t.Parallel()

	f := setup(t, nil)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	// Repeated, because a free turn and a gone client are both ready at once.
	for range 20 {
		require.ErrorIs(t, f.manager.CreateStubZone(ctx, stubZone(t, "corp.lantern", "192.0.2.2")), unbound.ErrNotStarted)
	}

	assert.Empty(t, f.contents(t))
	assert.Zero(t, f.control.reloads)
}

func TestReadsDuringAChange(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		files  map[string]string
		change func(*testing.T, *unbound.Manager) error
		before []string
		after  []string
		// reject has Unbound refuse the change, so that reads are also made during the rollback.
		reject bool
	}{
		{
			name:   "the first zone",
			before: []string{},
			change: func(t *testing.T, m *unbound.Manager) error {
				return m.CreateStubZone(t.Context(), stubZone(t, "corp.lantern", "192.0.2.2"))
			},
			after: []string{"corp.lantern 192.0.2.2"},
		},
		{
			name:  "an update",
			files: map[string]string{"lab.conf": labFile},
			change: func(t *testing.T, m *unbound.Manager) error {
				return m.UpdateStubZone(t.Context(), stubZone(t, "lab.lantern", "192.0.2.9"))
			},
			before: []string{"lab.lantern 192.0.2.1"},
			after:  []string{"lab.lantern 192.0.2.9"},
		},
		{
			name:  "a delete",
			files: map[string]string{"lab.conf": labFile},
			change: func(t *testing.T, m *unbound.Manager) error {
				return m.DeleteStubZone(t.Context(), stubZone(t, "lab.lantern", "192.0.2.1").Name)
			},
			before: []string{"lab.lantern 192.0.2.1"},
			after:  []string{},
		},
		{
			name:  "a rejected update",
			files: map[string]string{"lab.conf": labFile},
			change: func(t *testing.T, m *unbound.Manager) error {
				return m.UpdateStubZone(t.Context(), stubZone(t, "lab.lantern", "192.0.2.9"))
			},
			before: []string{"lab.lantern 192.0.2.1"},
			after:  []string{"lab.lantern 192.0.2.1"},
			reject: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			f := setup(t, tt.files)
			c := &hooked{}

			var (
				m      *unbound.Manager
				during [][]string
			)

			// From another goroutine, as a request would read, so the race detector sees it.
			c.onReload = func(int) {
				done := make(chan []string)
				go func() { done <- names(t, m) }()

				during = append(during, <-done)
			}
			if tt.reject {
				c.reload = []error{&unbound.CommandError{Output: []string{"error: reload"}}}
			}

			m = manage(t, f, c)

			err := tt.change(t, m)

			want := [][]string{tt.before}
			if tt.reject {
				require.Error(t, err)

				want = append(want, tt.before)
			} else {
				require.NoError(t, err)
			}

			assert.Equal(t, want, during)
			assert.Equal(t, tt.after, names(t, m))
		})
	}
}

// kill runs change until the hooks end its goroutine, which leaves the files as a killed service
// would.
func kill(t *testing.T, change func() error) {
	t.Helper()

	done := make(chan struct{})

	go func() {
		defer close(done)

		err := change()
		t.Error("the change returned", err)
	}()

	<-done
}

func TestUnfinishedChangeIsUndone(t *testing.T) {
	t.Parallel()

	update := func(t *testing.T, m *unbound.Manager) error {
		return m.UpdateStubZone(t.Context(), stubZone(t, "lab.lantern", "192.0.2.9"))
	}
	create := func(t *testing.T, m *unbound.Manager) error {
		return m.CreateStubZone(t.Context(), stubZone(t, "corp.lantern", "192.0.2.2"))
	}
	rejected := &unbound.CommandError{Output: []string{"error: reload"}}
	atReload := func() *hooked { return &hooked{onReload: func(int) { runtime.Goexit() }} }

	tests := []struct {
		name   string
		hooks  func() *hooked
		change func(*testing.T, *unbound.Manager) error
		zone   string
		// unwritten puts the previous files back by hand: killed after the record, before the write.
		unwritten bool
	}{
		{name: "a new file, before it is written", hooks: atReload, change: create, zone: "corp.lantern", unwritten: true},
		{name: "a changed file, before it is written", hooks: atReload, change: update, zone: "lab.lantern", unwritten: true},
		{name: "a new file, at the reload", hooks: atReload, change: create, zone: "corp.lantern"},
		{name: "a changed file, at the reload", hooks: atReload, change: update, zone: "lab.lantern"},
		{
			name:   "after the reload",
			hooks:  func() *hooked { return &hooked{onFlush: runtime.Goexit} },
			change: update, zone: "lab.lantern",
		},
		{
			name: "during the rollback, waiting for Unbound",
			hooks: func() *hooked {
				calls := 0

				return &hooked{control: control{reload: []error{rejected}}, onStatus: func() { //nolint:modernize // clearer
					if calls++; calls == 2 {
						runtime.Goexit()
					}
				}}
			},
			change: update, zone: "lab.lantern",
		},
		{
			name: "during the rollback, at its reload",
			hooks: func() *hooked {
				return &hooked{control: control{reload: []error{rejected}}, onReload: func(call int) { //nolint:modernize // clearer
					if call == 2 {
						runtime.Goexit()
					}
				}}
			},
			change: create, zone: "corp.lantern",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			files := map[string]string{"lab.conf": labFile}
			f := setup(t, files)
			killed := manage(t, f, tt.hooks())
			kill(t, func() error { return tt.change(t, killed) })

			if tt.unwritten {
				require.NoError(t, os.WriteFile(filepath.Join(f.dir, "lab.conf"), []byte(labFile), 0o600))

				if err := os.Remove(filepath.Join(f.dir, "stub-zones.conf")); err != nil {
					require.ErrorIs(t, err, fs.ErrNotExist)
				}
			}

			// The temporary file of a write that was cut short, and one that isn't the service's.
			leftover := filepath.Join(f.dir, "lab.conf.ABCDEFGHIJKLMNOPQRSTUVWXYZ.tmp")
			require.NoError(t, os.WriteFile(leftover, []byte("stub-"), 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(f.dir, "notes.tmp"), []byte("mine"), 0o600))

			c := &control{}
			require.NoError(t, manage(t, f, c).Recover(t.Context()))

			assert.Equal(t, map[string]string{"lab.conf": labFile, "notes.tmp": "mine"}, f.contents(t))
			assert.Equal(t, 1, c.reloads)
			assert.Equal(t, []string{tt.zone}, c.flushed)
		})
	}
}

func killed(t *testing.T) fixture {
	t.Helper()

	f := setup(t, map[string]string{"lab.conf": labFile})
	m := manage(t, f, &hooked{onReload: func(int) { runtime.Goexit() }})
	kill(t, func() error { return m.UpdateStubZone(t.Context(), stubZone(t, "lab.lantern", "192.0.2.9")) })

	return f
}

func TestFileEditedAfterAnUnfinishedChangeIsKept(t *testing.T) {
	t.Parallel()

	f := killed(t)
	edited := "stub-zone:\n  name: lab.lantern\n  stub-addr: 192.0.2.7\n"
	require.NoError(t, os.WriteFile(filepath.Join(f.dir, "lab.conf"), []byte(edited), 0o600))

	c := &control{}
	require.NoError(t, manage(t, f, c).Recover(t.Context()))

	assert.Equal(t, map[string]string{"lab.conf": edited}, f.contents(t))
	assert.Zero(t, c.reloads)
}

func TestUnfinishedChangeWithUnboundStopped(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		f := killed(t)

		stays := make([]error, 10000)
		for i := range stays {
			stays[i] = down
		}

		c := &control{status: stays}
		m := manage(t, f, c)

		require.NoError(t, m.Recover(t.Context()), "the service still starts")
		assert.Equal(t, labFile, f.contents(t)["lab.conf"])
		assert.Equal(t, []string{"lab.lantern 192.0.2.1"}, names(t, m))
		assert.Zero(t, c.reloads)

		// Unbound is still down at the next change, which must not hold up the queue.
		start := time.Now()
		err := m.CreateStubZone(t.Context(), stubZone(t, "corp.lantern", "192.0.2.2"))

		var rejected *unbound.RejectedError

		require.Error(t, err)
		assert.NotErrorAs(t, err, &rejected, "this change didn't reach Unbound")
		assert.Zero(t, time.Since(start))
		assert.Equal(t, []string{"lab.lantern 192.0.2.1"}, names(t, m))

		c.status = nil

		require.NoError(t, m.CreateStubZone(t.Context(), stubZone(t, "corp.lantern", "192.0.2.2")))

		assert.Equal(t, 2, c.reloads)
		assert.Equal(t, []string{"lab.lantern", "corp.lantern"}, c.flushed)
		assert.Equal(t, []string{"lab.conf", "stub-zones.conf"}, slices.Sorted(maps.Keys(f.contents(t))))
	})
}

func TestUnfinishedChangeOutsideAnyZone(t *testing.T) {
	t.Parallel()

	f := killed(t)
	record := filepath.Join(f.dir, "pending-change.json")
	data, err := os.ReadFile(record) //nolint:gosec // the manager's own file
	require.NoError(t, err)
	require.Contains(t, string(data), `"zone":"lab.lantern"`)
	// As a setting that has no cached answers to drop would record it.
	data = []byte(strings.Replace(string(data), `"zone":"lab.lantern"`, `"zone":""`, 1))
	require.NoError(t, os.WriteFile(record, data, 0o600)) //nolint:gosec // the test's own directory

	c := &control{}
	require.NoError(t, manage(t, f, c).Recover(t.Context()))

	assert.Equal(t, map[string]string{"lab.conf": labFile}, f.contents(t))
	assert.Equal(t, 1, c.reloads)
	assert.Empty(t, c.flushed)
}

func TestRecoveryThatCannotWriteFails(t *testing.T) {
	t.Parallel()

	if os.Getuid() == 0 {
		t.Skip("root writes to a read-only directory")
	}

	f := killed(t)
	m := manage(t, f, &control{})
	require.NoError(t, os.Chmod(f.dir, 0o500))                      //nolint:gosec // a directory needs the execute bit
	t.Cleanup(func() { assert.NoError(t, os.Chmod(f.dir, 0o750)) }) //nolint:gosec // as setup made it

	require.Error(t, m.Recover(t.Context()))
}

func TestReadsAfterARollbackThatCouldNotWrite(t *testing.T) {
	t.Parallel()

	if os.Getuid() == 0 {
		t.Skip("root writes to a read-only directory")
	}

	f := setup(t, map[string]string{"lab.conf": labFile})
	t.Cleanup(func() { assert.NoError(t, os.Chmod(f.dir, 0o750)) }) //nolint:gosec // as setup made it

	c := &hooked{onReload: func(int) {
		assert.NoError(t, os.Chmod(f.dir, 0o500)) //nolint:gosec // a directory needs the execute bit
	}}
	c.reload = []error{&unbound.CommandError{Output: []string{"error: reload"}}}
	m := manage(t, f, c)

	require.ErrorContains(t, m.UpdateStubZone(t.Context(), stubZone(t, "lab.lantern", "192.0.2.9")), "roll back")
	require.Contains(t, f.contents(t)["lab.conf"], "192.0.2.9", "the rejected file is still there")
	assert.Equal(t, []string{"lab.lantern 192.0.2.1"}, names(t, m))

	edited := "stub-zone:\n  name: lab.lantern\n  stub-addr: 192.0.2.7\n"
	require.NoError(t, os.WriteFile(filepath.Join(f.dir, "lab.conf"), []byte(edited), 0o600))
	assert.Equal(t, []string{"lab.lantern 192.0.2.7"}, names(t, m), "a later edit by hand shows")
}

func TestChangeThatCannotBeRecordedWritesNothing(t *testing.T) {
	t.Parallel()

	f := setup(t, map[string]string{"lab.conf": labFile})
	c := &hooked{}
	// The first call comes just before the record is written.
	c.onStatus = func() { require.NoError(t, os.Mkdir(filepath.Join(f.dir, "pending-change.json"), 0o750)) }
	m := manage(t, f, c)

	require.Error(t, m.UpdateStubZone(t.Context(), stubZone(t, "lab.lantern", "192.0.2.9")))

	data, err := os.ReadFile(filepath.Join(f.dir, "lab.conf"))
	require.NoError(t, err)
	assert.Equal(t, labFile, string(data))
	assert.Zero(t, c.reloads)
}

func TestFailureAmongSimultaneousChanges(t *testing.T) {
	t.Parallel()

	f := setup(t, nil)
	f.control.reload = []error{nil, nil, nil, &unbound.CommandError{Output: []string{"error: reload"}}}
	errs := make([]error, 10)
	zones := make([]conf.StubZone, len(errs))

	var wg sync.WaitGroup

	for i := range errs {
		zones[i] = stubZone(t, fmt.Sprintf("z%d.lantern", i), "192.0.2.1")

		wg.Go(func() { errs[i] = f.manager.CreateStubZone(t.Context(), zones[i]) })
	}

	wg.Wait()

	var want []string

	for i, err := range errs {
		if err == nil {
			want = append(want, zones[i].Name.String()+" 192.0.2.1")
		}
	}

	assert.Len(t, want, len(errs)-1)
	assert.Equal(t, want, names(t, f.manager))
}
