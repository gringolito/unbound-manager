//go:build unix

package unbound_test

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/gringolito/unbound-manager/conf"
	"github.com/gringolito/unbound-manager/unbound"
)

// waitingForReaders reports whether a goroutine is blocked taking a write lock that readers hold.
func waitingForReaders() bool {
	stacks := make([]byte, 1<<20)

	return strings.Contains(string(stacks[:runtime.Stack(stacks, true)]), "[sync.RWMutex.Lock")
}

// Not parallel, so that the only locks seen are this test's.
func TestReadWhileARollbackRemovesAFile(t *testing.T) {
	f := setup(t, nil)
	// Sorts before stub-zones.conf, and a read of it lasts until the writer closes it.
	fifo := filepath.Join(f.dir, "a.conf")

	type result struct {
		zones []conf.StubZone
		err   error
	}

	var (
		m      *unbound.Manager
		writer *os.File
	)

	read := make(chan result, 1)
	reading := make(chan struct{})
	c := &hooked{}
	c.reload = []error{&unbound.CommandError{Output: []string{"error: reload"}}}
	c.onReload = func(call int) {
		if call != 1 {
			return
		}

		assert.NoError(t, syscall.Mkfifo(fifo, 0o644)) //nolint:testifylint // not the test's goroutine

		go func() {
			zones, err := m.StubZones()
			read <- result{zones, err}
		}()

		// Returns once the read has listed the files and opened this one.
		var err error

		writer, err = os.OpenFile(fifo, os.O_WRONLY, 0) //nolint:gosec // the test's own FIFO
		assert.NoError(t, err)                          //nolint:testifylint // not the test's goroutine
		close(reading)
	}
	m = manage(t, f, c)

	changed := make(chan error, 1)
	zone := stubZone(t, "corp.lantern", "192.0.2.2")

	go func() { changed <- m.CreateStubZone(t.Context(), zone) }()

	<-reading

	// The rollback has either removed the file or is waiting for the read to end.
	require.Eventually(t, func() bool {
		_, err := os.Stat(filepath.Join(f.dir, "stub-zones.conf"))

		return os.IsNotExist(err) || waitingForReaders()
	}, 10*time.Second, time.Millisecond)

	_, err := writer.WriteString(labFile)
	require.NoError(t, err)
	require.NoError(t, writer.Close())

	got := <-read
	require.NoError(t, got.err)
	assert.Equal(t, []conf.StubZone{stubZone(t, "lab.lantern", "192.0.2.1")}, got.zones)

	var rejected *unbound.RejectedError
	require.ErrorAs(t, <-changed, &rejected)
}
