//go:build integration

package integration_test

import (
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSimultaneousChanges(t *testing.T) {
	e := setup(t)
	startStub(t, firstStub, firstAnswer)
	e.startService()

	token := e.token("unbound:write")
	statuses := make([]int, 10)
	bodies := make([]string, len(statuses))
	errs := make([]error, len(statuses))

	var wg sync.WaitGroup

	for i := range statuses {
		body := fmt.Sprintf(`{"name":"z%d.lantern","addresses":["127.0.0.2"]}`, i)

		wg.Go(func() { statuses[i], bodies[i], errs[i] = e.send(http.MethodPost, "/stub-zones", body, token) })
	}

	wg.Wait()

	assert.Equal(t, make([]error, len(errs)), errs)
	assert.Equal(t, slices.Repeat([]int{http.StatusCreated}, len(statuses)), statuses, bodies)

	for i := range statuses {
		assert.Equal(t, firstAnswer, lookup(t, fmt.Sprintf("host.z%d.lantern.", i)))
	}
}

func TestServiceKilledDuringAChange(t *testing.T) {
	reload := `unbound-control "$@"` + "\n"

	tests := []struct {
		name       string
		beforeKill string
	}{
		{name: "Unbound still has the previous files"},
		{name: "Unbound has the new files", beforeKill: reload},
		{name: "Unbound stopped", beforeKill: "chmod 600 " + zonesFile + "\n" + reload},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := setup(t)
			startStub(t, firstStub, firstAnswer)
			startStub(t, secondStub, secondAnswer)

			control, arm := filepath.Join(e.dir, "unbound-control"), filepath.Join(e.dir, "armed")
			writeFile(t, control, "#!/bin/sh\n"+
				"if [ \"$3\" = reload_keep_cache ] && [ -e "+strconv.Quote(arm)+" ]; then\n"+
				"rm "+strconv.Quote(arm)+"\n"+
				tt.beforeKill+
				"kill -9 $PPID\n"+
				"exit 0\n"+
				"fi\n"+
				"exec unbound-control \"$@\"\n", 0o755)
			e.startService(func(flags map[string]string) { flags["unbound-control"] = control })

			status, body := e.call(http.MethodPost, "/stub-zones", createCorp)
			require.Equal(t, http.StatusCreated, status, body)

			previous := readFile(t, zonesFile)
			writeFile(t, arm, "", 0o644)

			_, _, err := e.send(http.MethodPut, "/stub-zones/corp.lantern", `{"addresses":["127.0.0.3"]}`,
				e.token("unbound:write"))
			require.Error(t, err, "the service was killed")

			select {
			case <-e.service.exited:
			case <-time.After(10 * time.Second):
				t.Fatal("the service is still running")
			}

			require.NotEqual(t, previous, readFile(t, zonesFile))

			e.startService()

			assert.Equal(t, previous, readFile(t, zonesFile))
			assert.Equal(t, []string{"stub-zones.conf"}, managedFiles(t))
			assert.Equal(t, firstAnswer, lookup(t, host))
		})
	}
}
