package conf_test

import (
	"errors"
	"io/fs"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/gringolito/unbound-manager/conf"
)

// files holds a configuration in memory. An include reads the files its space-separated pattern
// lists.
type files map[string]string

func (f files) Include(pattern string) ([]string, error) { return strings.Fields(pattern), nil }

func (f files) Read(path string) ([]byte, error) {
	data, ok := f[path]
	if !ok {
		return nil, fs.ErrNotExist
	}

	return []byte(data), nil
}

// walk returns each statement as "file clause key value…".
func walk(f files) ([]string, error) {
	var statements []string

	err := conf.Walk("main", f, func(s conf.Statement) {
		statements = append(statements, strings.Join(append([]string{s.File, s.Clause, s.Key}, s.Values...), "|"))
	})

	return statements, err
}

func TestWalk(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		files files
		want  []string
	}{
		{
			name:  "several statements on a line",
			files: files{"main": "server: verbosity: 1 stub-zone:name:\"a\"stub-addr:192.0.2.1"},
			want:  []string{"main|server|verbosity|1", "main|stub-zone|name|a", "main|stub-zone|stub-addr|192.0.2.1"},
		},
		{
			name:  "comments, blank lines and CRLF",
			files: files{"main": "# server:\r\n\r\nserver: # verbosity: 1\r\n  verbosity:\r\n  # 2\r\n  3 # 4\r\n"},
			want:  []string{"main|server|verbosity|3"},
		},
		{
			name:  "quotes and escapes are kept as written",
			files: files{"main": `server: identity: 'a "b" # c' version: "d\"e" nsid: f\ g#h`},
			want:  []string{`main|server|identity|a "b" # c`, `main|server|version|d\"e`, `main|server|nsid|f\ g#h`},
		},
		{
			name: "settings with several values",
			files: files{"main": "server: access-control: ::/0 refuse\nlocal-zone: \"a.\" static\n" +
				"access-control-tag-data: 192.0.2.0/24 t \"A 1\" do-not-query-address: ::"},
			want: []string{
				"main|server|access-control|::/0|refuse",
				"main|server|local-zone|a.|static",
				"main|server|access-control-tag-data|192.0.2.0/24|t|A 1",
				"main|server|do-not-query-address|::",
			},
		},
		{
			name:  "a value that looks like a keyword",
			files: files{"main": "server: identity: server: verbosity: 1"},
			want:  []string{"main|server|identity|server:", "main|server|verbosity|1"},
		},
		{
			name: "include continues the clause",
			files: files{
				"main": "stub-zone: include: \"one two\" stub-host: d",
				"one":  "name: a",
				"two":  "stub-addr: b forward-zone: name: c",
			},
			want: []string{
				"one|stub-zone|name|a", "two|stub-zone|stub-addr|b",
				"two|forward-zone|name|c", "main|forward-zone|stub-host|d",
			},
		},
		{
			name: "include where a value is expected",
			files: files{
				"main":  "stub-zone: name:\ninclude:\n value stub-first: yes",
				"value": "a",
			},
			want: []string{"value|stub-zone|name|a", "main|stub-zone|stub-first|yes"},
		},
		{
			name: "include-toplevel ends the clause before and after",
			files: files{
				"main": "server: include-toplevel: \"one two\" verbosity: 1",
				"one":  "name: a stub-zone:",
				"two":  "name: b view:",
			},
			want: []string{"one||name|a", "two||name|b", "main||verbosity|1"},
		},
		{
			name:  "a file included twice is read twice",
			files: files{"main": "include: one include: one", "one": "server: verbosity: 1"},
			want:  []string{"one|server|verbosity|1", "one|server|verbosity|1"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := walk(tt.files)

			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestWalkNamesTheFileItCantFollow(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		content string
	}{
		{name: "a keyword without a colon", content: "server"},
		{name: "a quoted keyword", content: `"server:"`},
		{name: "a second value", content: "verbosity: 1 2"},
		{name: "an open quote", content: "identity: \"a\nb\""},
		{name: "a lone backslash", content: "identity: a\\"},
		{name: "a missing value", content: "identity:"},
		{name: "a missing include name", content: "include:"},
		{name: "a cycle", content: "include: one"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := walk(files{"main": "include: one", "one": tt.content, "main2": ""})

			fileErr, ok := errors.AsType[*conf.FileError](err)
			require.True(t, ok, "error: %v", err)
			assert.Equal(t, "one", fileErr.File)
		})
	}
}

func TestDeclaredName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		input string
		want  string // empty when no Name can equal the input
	}{
		{name: "case and trailing dot", input: "Corp.LANTERN.", want: "corp.lantern"},
		{name: "escaped character", input: `c\orp.lantern`, want: "corp.lantern"},
		{name: "decimal escape", input: `\067orp.lantern`, want: "corp.lantern"},
		{name: "escaped final letter", input: `corp.lanter\n`, want: "corp.lantern"},
		{name: "escaped dot", input: `corp\.lantern`},
		{name: "decimal dot", input: `corp\046lantern`},
		{name: "escape out of range", input: `\999`},
		{name: "unfinished escape", input: `corp\`},
		{name: "root", input: "."},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, ok := conf.DeclaredName(tt.input)

			assert.Equal(t, tt.want != "", ok)
			assert.Equal(t, tt.want, got.String())
		})
	}
}
