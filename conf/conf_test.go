package conf_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/gringolito/unbound-manager/conf"
)

func TestParseName(t *testing.T) {
	t.Parallel()

	label63 := strings.Repeat("a", 63)
	longest := label63 + "." + label63 + "." + label63 + "." + strings.Repeat("a", 61)

	tests := []struct {
		name    string
		input   string
		want    string
		wantErr bool
	}{
		{name: "case and trailing dot", input: "Corp.Example.NET.", want: "corp.example.net"},
		{name: "single label", input: "lan", want: "lan"},
		{name: "underscore and hyphen", input: "_msdcs.ad-1.lan", want: "_msdcs.ad-1.lan"},
		{name: "punycode", input: "xn--bcher-kva.example", want: "xn--bcher-kva.example"},
		{name: "longest", input: longest + ".", want: longest},
		{name: "too long", input: longest + "a", wantErr: true},
		{name: "label too long", input: label63 + "a.lan", wantErr: true},
		{name: "empty", input: "", wantErr: true},
		{name: "root", input: ".", wantErr: true},
		{name: "two trailing dots", input: "lan..", wantErr: true},
		{name: "empty label", input: "a..lan", wantErr: true},
		{name: "leading dot", input: ".lan", wantErr: true},
		{name: "leading hyphen", input: "-a.lan", wantErr: true},
		{name: "trailing hyphen", input: "a-.lan", wantErr: true},
		{name: "space", input: "a lan", wantErr: true},
		{name: "tab", input: "a\tlan", wantErr: true},
		{name: "colon", input: "server:", wantErr: true},
		{name: "backslash", input: `a\.lan`, wantErr: true},
		{name: "non-ASCII", input: "bücher.example", wantErr: true},
		{name: "Kelvin sign that lowercases to ASCII", input: "\u212A.lan", wantErr: true},
		{name: "null byte", input: "lan\x00", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := conf.ParseName(tt.input)

			assert.Equal(t, tt.wantErr, err != nil, "error: %v", err)
			assert.Equal(t, tt.want, got.String())
		})
	}
}

func TestParsersRejectConfigurationSyntaxAtEveryPosition(t *testing.T) {
	t.Parallel()

	inserts := map[string]string{
		"line feed":       "\n",
		"carriage return": "\r",
		"double quote":    `"`,
		"single quote":    "'",
		"comment":         "#",
		"line separator":  "\u2028",
		"new directive":   "\nserver:",
	}
	parsers := map[string]struct {
		valid string
		parse func(string) error
	}{
		"name":         {valid: "corp.example.net.", parse: parseName},
		"IPv4 address": {valid: "192.0.2.53", parse: parseAddress},
		"IPv6 address": {valid: "2001:db8::53", parse: parseAddress},
		"mapped":       {valid: "::ffff:192.0.2.1", parse: parseAddress},
	}

	for kind, parser := range parsers {
		for insertion, text := range inserts {
			t.Run(kind+" with "+insertion, func(t *testing.T) {
				t.Parallel()

				require.NoError(t, parser.parse(parser.valid))

				for i := range len(parser.valid) + 1 {
					input := parser.valid[:i] + text + parser.valid[i:]
					assert.Error(t, parser.parse(input), "%q", input)
				}
			})
		}
	}
}

func parseName(s string) error {
	_, err := conf.ParseName(s)
	return err
}

func parseAddress(s string) error {
	_, err := conf.ParseAddress(s)
	return err
}

func TestParseAddress(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		input   string
		want    string
		wantErr bool
	}{
		{name: "IPv4", input: "192.0.2.53", want: "192.0.2.53"},
		{name: "IPv6 long form", input: "2001:DB8:0:0::53", want: "2001:db8::53"},
		{name: "IPv4-mapped", input: "::FFFF:C000:201", want: "::ffff:192.0.2.1"},
		{name: "one group shortened at the start", input: "::2:3:4:5:6:7:8", want: "0:2:3:4:5:6:7:8"},
		{name: "one group shortened at the end", input: "1:2:3:4:5:6:7::", want: "1:2:3:4:5:6:7:0"},
		{name: "leading zero", input: "192.0.2.053", wantErr: true},
		{name: "zone identifier", input: "fe80::1%eth0", wantErr: true},
		{name: "zone with a line break", input: "fe80::1%x\nserver:", wantErr: true},
		{name: "port", input: "192.0.2.53@5353", wantErr: true},
		{name: "prefix", input: "192.0.2.0/24", wantErr: true},
		{name: "host name", input: "ns.example.net", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := conf.ParseAddress(tt.input)
			if tt.wantErr {
				assert.ErrorIs(t, err, conf.ErrInvalidAddress)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.want, got.String())
		})
	}
}

// zonesText flattens zones so a test can compare them with literals.
func zonesText(zones []conf.StubZone) []string {
	var text []string //nolint:prealloc // nil for no zones, as the expected values are

	for _, zone := range zones {
		line := zone.Name.String()
		for _, address := range zone.Addresses {
			line += " " + address.String()
		}

		text = append(text, line)
	}

	return text
}

func TestParseStubZones(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		input   string
		want    []string
		wantErr bool
	}{
		{name: "empty", input: ""},
		{name: "comments only", input: "# nothing\n\n  # here\n"},
		{
			name: "edited by hand",
			input: "stub-zone: # office\r\n\tname: Corp.Lantern.\r\n\tstub-addr: '192.0.2.1'\r\n" +
				"  stub-addr: \"2001:DB8::1\" # second\n\nstub-zone:\n  stub-addr: 192.0.2.2\n  name: lab",
			want: []string{"corp.lantern 192.0.2.1 2001:db8::1", "lab 192.0.2.2"},
		},
		{name: "no address", input: "stub-zone:\n  name: lab\n", wantErr: true},
		{name: "no name", input: "stub-zone:\n  stub-addr: 192.0.2.1\n", wantErr: true},
		{name: "two names", input: "stub-zone:\n  name: a\n  name: b\n  stub-addr: 192.0.2.1\n", wantErr: true},
		{name: "option it would drop", input: "stub-zone:\n  name: a\n  stub-addr: 192.0.2.1\n  stub-first: yes\n", wantErr: true},
		{name: "address with a port", input: "stub-zone:\n  name: a\n  stub-addr: 192.0.2.1@5353\n", wantErr: true},
		{name: "another clause", input: "server:\n  verbosity: 1\n", wantErr: true},
		{name: "attribute outside a zone", input: "name: a\n", wantErr: true},
		{name: "two directives on a line", input: "stub-zone:\n  name: a stub-addr: 192.0.2.1\n", wantErr: true},
		{name: "unclosed quote", input: "stub-zone:\n  name: \"a\n", wantErr: true},
		{name: "not a configuration", input: "{}", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			zones, err := conf.ParseStubZones([]byte(tt.input))

			assert.Equal(t, tt.wantErr, err != nil, "error: %v", err)
			assert.Equal(t, tt.want, zonesText(zones))
		})
	}
}

func TestRenderStubZones(t *testing.T) {
	t.Parallel()

	name, err := conf.ParseName("Corp.Lantern.")
	require.NoError(t, err)
	first, err := conf.ParseAddress("192.0.2.1")
	require.NoError(t, err)
	second, err := conf.ParseAddress("2001:DB8::1")
	require.NoError(t, err)

	got := conf.RenderStubZones([]conf.StubZone{{Name: name, Addresses: []conf.Address{first, second}}})

	assert.Equal(t, "# Written by unbound-manager. A change through the API rewrites this file.\n"+
		"stub-zone:\n  name: \"corp.lantern\"\n  stub-addr: 192.0.2.1\n  stub-addr: 2001:db8::1\n", string(got))
}

func TestReplaceInclude(t *testing.T) {
	t.Parallel()

	files := []string{"/etc/unbound/m.d/a.conf", "/etc/unbound/m.d/b.conf.tmp"}
	replaced := "include-toplevel: \"/etc/unbound/m.d/a.conf\" include-toplevel: \"/etc/unbound/m.d/b.conf.tmp\"\n"

	tests := []struct {
		name    string
		input   string
		want    string
		wantErr bool
	}{
		{
			name:  "quoted, between other lines",
			input: "server:\ninclude-toplevel: \"/etc/unbound/m.d/*.conf\"\nremote-control:\n",
			want:  "server:\n" + replaced + "remote-control:\n",
		},
		{name: "unquoted without a final line break", input: "include-toplevel: /etc/unbound/m.d/*.conf", want: replaced},
		{
			name:  "repeated",
			input: "include-toplevel: /etc/unbound/m.d/*.conf\ninclude-toplevel: /etc/unbound/m.d/*.conf\n",
			want:  replaced + "\n",
		},
		{name: "commented out", input: "# include-toplevel: \"/etc/unbound/m.d/*.conf\"\n", wantErr: true},
		{name: "another directory", input: "include-toplevel: \"/etc/unbound/unbound.conf.d/*.conf\"\n", wantErr: true},
		{name: "plain include", input: "include: \"/etc/unbound/m.d/*.conf\"\n", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := conf.ReplaceInclude([]byte(tt.input), "/etc/unbound/m.d", files)
			if tt.wantErr {
				assert.ErrorIs(t, err, conf.ErrNoInclude)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.want, string(got))
		})
	}
}
