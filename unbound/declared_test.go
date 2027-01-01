package unbound_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/gringolito/unbound-manager/unbound"
)

const corpStub = "stub-zone:\n  name: corp.lantern\n  stub-addr: 192.0.2.7\n"

// setupElsewhere is a setup whose main configuration holds head before the managed include. BASE in
// head and in the contents of elsewhere stands for the main configuration's directory.
func setupElsewhere(t *testing.T, head string, elsewhere, managed map[string]string) (fixture, string) {
	t.Helper()

	f := setup(t, managed)
	base := filepath.Dir(f.dir)

	for name, content := range elsewhere {
		path := filepath.Join(base, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		require.NoError(t, os.WriteFile(path, []byte(strings.ReplaceAll(content, "BASE", base)), 0o600))
	}

	main := strings.ReplaceAll(head, "BASE", base) + "include-toplevel: \"" + f.dir + "/*.conf\"\n"
	require.NoError(t, os.WriteFile(filepath.Join(base, "unbound.conf"), []byte(main), 0o600))

	return f, base
}

func TestCreateStubZoneDeclaredElsewhere(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		head  string
		files map[string]string
		// want is the file the error names, relative to the main configuration's directory.
		want string
	}{
		{name: "in the main configuration", head: corpStub, want: "unbound.conf"},
		{
			name:  "in another case with a trailing dot",
			head:  "include: BASE/corp.conf\n",
			files: map[string]string{"corp.conf": "stub-zone: name: \"CORP.Lantern.\" stub-addr: 192.0.2.7\n"},
			want:  "corp.conf",
		},
		{
			name:  "written with escapes",
			head:  "include: BASE/corp.conf\n",
			files: map[string]string{"corp.conf": "stub-zone:\n  name: '\\067orp.lan\\tern'\n"},
			want:  "corp.conf",
		},
		{
			name: "included by an included file",
			head: "include-toplevel: \"BASE/first.conf\"\n",
			files: map[string]string{
				"first.conf":  "server:\n  include: \"BASE/second.conf\"\n",
				"second.conf": corpStub,
			},
			want: "second.conf",
		},
		{
			name:  "a name from an include inside the zone",
			head:  "stub-zone:\n  include: BASE/name.part\n",
			files: map[string]string{"name.part": "name: corp.lantern\n"},
			want:  "name.part",
		},
		{
			name:  "behind a wildcard",
			head:  "include: \"BASE/d/*.conf\"\n",
			files: map[string]string{"d/a.conf": "server:\n", "d/b.conf": corpStub},
			want:  "d/b.conf",
		},
		{
			name:  "behind braces and a bracket",
			head:  "include: \"BASE/{x,d}/[!a].conf\"\n",
			files: map[string]string{"d/b.conf": corpStub},
			want:  "d/b.conf",
		},
		{
			name:  "relative to the directory option",
			head:  "server:\n  directory: BASE/run\n  include: \"local/*.conf\"\n",
			files: map[string]string{"run/local/corp.conf": corpStub},
			want:  "run/local/corp.conf",
		},
		{
			name:  "relative to the main configuration's directory by default",
			head:  "include: corp.conf\n",
			files: map[string]string{"corp.conf": corpStub},
			want:  "corp.conf",
		},
		{
			name:  "inside the chroot",
			head:  "server:\n  chroot: BASE/jail\ninclude: /corp.conf\n",
			files: map[string]string{"jail/corp.conf": corpStub},
			want:  "jail/corp.conf",
		},
		{
			name: "as a forward zone, which Unbound prefers",
			head: "forward-zone:\n  name: corp.lantern\n  forward-addr: 192.0.2.7\n",
			want: "unbound.conf",
		},
		{
			name: "as an authoritative zone, which Unbound prefers",
			head: "auth-zone:\n  name: corp.lantern\n",
			want: "unbound.conf",
		},
		{
			name: "as a response policy zone that answers",
			head: "rpz:\n  name: corp.lantern\n  for-downstream: yes\n",
			want: "unbound.conf",
		},
		{
			name: "as a response policy zone that says so before its name",
			head: "rpz:\n  for-downstream: yes\n  name: corp.lantern\n",
			want: "unbound.conf",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			f, base := setupElsewhere(t, tt.head, tt.files, nil)

			err := f.manager.CreateStubZone(t.Context(), stubZone(t, "corp.lantern", "192.0.2.2"))

			var exists *unbound.ExistsError
			require.ErrorAs(t, err, &exists)
			assert.Equal(t, filepath.Join(base, tt.want), exists.File)
			assert.Empty(t, f.contents(t))
			assert.Empty(t, f.control.checked)
			assert.Zero(t, f.control.reloads)
		})
	}
}

func TestCreateStubZoneNotDeclaredElsewhere(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		head  string
		files map[string]string
	}{
		{name: "commented out", head: "# stub-zone:\n#   name: corp.lantern\n"},
		{name: "local zone", head: "server:\n  local-zone: corp.lantern transparent\n"},
		{name: "view", head: "view:\n  name: corp.lantern\n"},
		{name: "subdomain", head: "stub-zone:\n  name: a.corp.lantern\n"},
		{name: "a dot inside a label", head: "stub-zone:\n  name: corp\\.lantern\n"},
		{name: "another setting with the name", head: "stub-zone:\n  name: other.lantern\n  stub-host: corp.lantern\n"},
		{name: "a response policy zone that only filters", head: "rpz:\n  name: corp.lantern\n"},
		{
			name: "another response policy zone answers",
			head: "rpz:\n  name: other.lantern\n  for-downstream: yes\nrpz:\n  name: corp.lantern\n",
		},
		{
			name:  "a hidden file that the wildcard skips",
			head:  "include: \"BASE/d/*.conf\"\n",
			files: map[string]string{"d/.corp.conf": corpStub},
		},
		{name: "a file that nothing includes", files: map[string]string{"corp.conf": corpStub}},
		// unbound-checkconf reports this one.
		{name: "a missing include", head: "include: BASE/none.conf\n"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			f, _ := setupElsewhere(t, tt.head, tt.files, nil)

			require.NoError(t, f.manager.CreateStubZone(t.Context(), stubZone(t, "corp.lantern", "192.0.2.2")))
			assert.Equal(t, 1, f.control.reloads)
		})
	}
}

func TestAManagedZoneAlsoDeclaredElsewhere(t *testing.T) {
	t.Parallel()

	f, base := setupElsewhere(t, corpStub, nil, map[string]string{"corp.conf": corpStub})
	main, err := os.ReadFile(filepath.Join(base, "unbound.conf")) //nolint:gosec // the test's own file
	require.NoError(t, err)

	err = f.manager.UpdateStubZone(t.Context(), stubZone(t, "corp.lantern", "192.0.2.2"))

	var exists *unbound.ExistsError
	require.ErrorAs(t, err, &exists)
	assert.Equal(t, filepath.Join(base, "unbound.conf"), exists.File)
	assert.Equal(t, map[string]string{"corp.conf": corpStub}, f.contents(t))
	assert.Zero(t, f.control.reloads)

	// Deleting is how a client resolves the conflict, leaving the administrator's zone.
	require.NoError(t, f.manager.DeleteStubZone(t.Context(), stubZone(t, "corp.lantern", "192.0.2.2").Name))
	assert.Equal(t, map[string]string{"corp.conf": written}, f.contents(t))
	assert.Equal(t, 1, f.control.reloads)

	after, err := os.ReadFile(filepath.Join(base, "unbound.conf")) //nolint:gosec // the test's own file
	require.NoError(t, err)
	assert.Equal(t, string(main), string(after))
}

func TestCreateStubZoneWithAFileThatCantBeSearched(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		head  string
		files map[string]string
		// closed is a path whose permissions are removed.
		closed string
		want   string
	}{
		{
			name:   "unreadable file",
			head:   "include: BASE/corp.conf\n",
			files:  map[string]string{"corp.conf": corpStub},
			closed: "corp.conf",
			want:   "corp.conf",
		},
		{
			name:   "a file in a directory that can't be searched",
			head:   "include: BASE/d/corp.conf\n",
			files:  map[string]string{"d/corp.conf": corpStub},
			closed: "d",
			want:   "d/corp.conf",
		},
		{
			name: "an include from a home directory",
			head: "include: ~/corp.conf\n",
			want: "unbound.conf",
		},
		{
			name:   "unlistable directory",
			head:   "include: \"BASE/d/*.conf\"\n",
			files:  map[string]string{"d/corp.conf": corpStub},
			closed: "d",
			want:   "d",
		},
		{
			name:  "not Unbound's syntax",
			head:  "include: BASE/corp.conf\n",
			files: map[string]string{"corp.conf": "stub-zone:\n  name \"corp.lantern\"\n"},
			want:  "corp.conf",
		},
		{
			name:  "a file that includes itself",
			head:  "include: BASE/corp.conf\n",
			files: map[string]string{"corp.conf": "include: BASE/corp.conf\n"},
			want:  "corp.conf",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if tt.closed != "" && os.Geteuid() == 0 {
				t.Skip("root reads every file")
			}

			f, base := setupElsewhere(t, tt.head, tt.files, nil)

			if tt.closed != "" {
				path := filepath.Join(base, tt.closed)
				info, err := os.Stat(path)
				require.NoError(t, err)
				require.NoError(t, os.Chmod(path, 0))
				t.Cleanup(func() { assert.NoError(t, os.Chmod(path, info.Mode()&fs.ModePerm)) })
			}

			err := f.manager.CreateStubZone(t.Context(), stubZone(t, "corp.lantern", "192.0.2.2"))

			var unreadable *unbound.UnreadableError
			require.ErrorAs(t, err, &unreadable)
			assert.Equal(t, filepath.Join(base, tt.want), unreadable.File)
			assert.Empty(t, f.contents(t))
			assert.Zero(t, f.control.reloads)
		})
	}
}
