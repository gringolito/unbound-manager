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
		"IPv4 network": {valid: "10.0.0.0/8", parse: parseNetwork},
		"IPv6 network": {valid: "2001:db8::/32", parse: parseNetwork},
		"action":       {valid: "allow_snoop", parse: parseAction},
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

func parseNetwork(s string) error {
	_, err := conf.ParseNetwork(s)
	return err
}

func parseAction(s string) error {
	_, err := conf.ParseAction(s)
	return err
}

func TestParseNetwork(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		input string
		// want is empty when the input is rejected.
		want string
	}{
		{name: "IPv4", input: "10.0.0.0/8", want: "10.0.0.0/8"},
		{name: "host bits", input: "10.1.2.3/8", want: "10.0.0.0/8"},
		{name: "IPv4 host", input: "192.0.2.1", want: "192.0.2.1/32"},
		{name: "IPv6 host", input: "2001:DB8::1", want: "2001:db8::1/128"},
		{name: "IPv6 long form with host bits", input: "2001:DB8:0:0:0:0:0:53/32", want: "2001:db8::/32"},
		{name: "everything", input: "0.0.0.0/0", want: "0.0.0.0/0"},
		{name: "everything over IPv6", input: "::/0", want: "::/0"},
		{name: "IPv4-mapped", input: "::FFFF:C000:201/120", want: "::ffff:192.0.2.0/120"},
		{
			name:  "longest",
			input: "0000:0000:0000:0000:0000:ffff:192.168.100.100/128", want: "::ffff:192.168.100.100/128",
		},
		{name: "IPv4 length too long", input: "10.0.0.0/33"},
		{name: "IPv6 length too long", input: "::/129"},
		{name: "leading zero in the length", input: "10.0.0.0/08"},
		{name: "signed length", input: "10.0.0.0/+8"},
		{name: "no length", input: "10.0.0.0/"},
		{name: "two lengths", input: "10.0.0.0/8/9"},
		{name: "short address", input: "10/8"},
		{name: "zone identifier", input: "fe80::1%eth0"},
		{name: "zone identifier before the length", input: "fe80::1%eth0/64"},
		{name: "zone identifier after the length", input: "fe80::/64%eth0"},
		{name: "netmask", input: "10.0.0.0/255.0.0.0"},
		{name: "empty", input: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := conf.ParseNetwork(tt.input)
			if tt.want == "" {
				assert.ErrorIs(t, err, conf.ErrInvalidNetwork)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.want, got.String())
		})
	}
}

// What Unbound 1.19.2 does with each netblock.
func TestDeclaredNetwork(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		input string
		// want is empty for a netblock that no network can equal.
		want string
	}{
		{name: "host bits", input: "127.9.9.9/8", want: "127.0.0.0/8"},
		{name: "no length", input: "127.0.0.1", want: "127.0.0.1/32"},
		{name: "IPv6 spelled out", input: "2001:DB8:0000::1/32", want: "2001:db8::/32"},
		{name: "leading zero in the length", input: "127.0.0.1/08", want: "127.0.0.0/8"},
		{name: "signed length", input: "10.1.0.0/+8", want: "10.0.0.0/8"},
		{name: "text after the length", input: "10.1.0.0/8x", want: "10.0.0.0/8"},
		{name: "second length", input: "10.1.0.0/8/9", want: "10.0.0.0/8"},
		{name: "zone identifier", input: "::1%lo", want: "::1/128"},
		{name: "zone identifier with a length", input: "fe80::1%nosuch/64", want: "fe80::/64"},
		{name: "zero", input: "10.0.0.0/0", want: "0.0.0.0/0"},
		{name: "zero written twice", input: "10.0.0.0/00"},
		{name: "negative", input: "10.0.0.0/-1"},
		{name: "too long", input: "10.0.0.0/33"},
		{name: "not a number", input: "10.0.0.0/x"},
		{name: "no length after the slash", input: "10.0.0.0/"},
		{name: "leading zero in the address", input: "010.0.0.1"},
		{name: "short address", input: "10.1/8"},
		{name: "IPv4 with a zone identifier", input: "10.0.0.1%lo"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, ok := conf.DeclaredNetwork(tt.input)

			require.Equal(t, tt.want != "", ok)

			if ok {
				assert.Equal(t, tt.want, got.String())
			}
		})
	}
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

// rulesText flattens rules so a test can compare them with literals.
func rulesText(rules []conf.AccessControlRule) []string {
	var text []string //nolint:prealloc // nil for no rules, as the expected values are

	for _, rule := range rules {
		text = append(text, rule.Network.String()+" "+rule.Action.String())
	}

	return text
}

func TestParse(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		input   string
		want    []string
		rules   []string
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
		{name: "empty server clause", input: "server:\n"},
		{
			name: "rules edited by hand",
			input: "server: # office\r\n\taccess-control: 10.1.2.3/8 allow\r\n" +
				"  access-control: \"2001:DB8::1\" 'refuse' # lab\n  access-control:\t192.0.2.1\tdeny",
			rules: []string{"10.0.0.0/8 allow", "2001:db8::1/128 refuse", "192.0.2.1/32 deny"},
		},
		{
			name: "both kinds, in turns",
			input: "server:\n  access-control: 10.0.0.0/8 allow\nstub-zone:\n  name: lab\n  stub-addr: 192.0.2.1\n" +
				"server:\n  access-control: 192.0.2.0/24 deny\n",
			want:  []string{"lab 192.0.2.1"},
			rules: []string{"10.0.0.0/8 allow", "192.0.2.0/24 deny"},
		},
		{name: "rule without an action", input: "server:\n  access-control: 10.0.0.0/8\n", wantErr: true},
		{name: "unknown action", input: "server:\n  access-control: 10.0.0.0/8 permit\n", wantErr: true},
		{name: "not a netblock", input: "server:\n  access-control: lan allow\n", wantErr: true},
		{name: "a third value", input: "server:\n  access-control: 10.0.0.0/8 allow deny\n", wantErr: true},
		{name: "rule outside a clause", input: "access-control: 10.0.0.0/8 allow\n", wantErr: true},
		{name: "rule in a stub zone", input: "stub-zone:\n  access-control: 10.0.0.0/8 allow\n", wantErr: true},
		{name: "zone address after a server clause", input: "stub-zone:\n  name: a\nserver:\n  stub-addr: 192.0.2.1\n", wantErr: true},
		{name: "a clause with a value", input: "server: yes\n", wantErr: true},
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

			settings, err := conf.Parse([]byte(tt.input))

			assert.Equal(t, tt.wantErr, err != nil, "error: %v", err)
			assert.Equal(t, tt.want, zonesText(settings.StubZones))
			assert.Equal(t, tt.rules, rulesText(settings.AccessControl))
		})
	}
}

func TestRender(t *testing.T) {
	t.Parallel()

	name, err := conf.ParseName("Corp.Lantern.")
	require.NoError(t, err)
	first, err := conf.ParseAddress("192.0.2.1")
	require.NoError(t, err)
	second, err := conf.ParseAddress("2001:DB8::1")
	require.NoError(t, err)

	network, err := conf.ParseNetwork("2001:DB8::1/32")
	require.NoError(t, err)
	action, err := conf.ParseAction("allow")
	require.NoError(t, err)

	zones := []conf.StubZone{{Name: name, Addresses: []conf.Address{first, second}}}
	rules := []conf.AccessControlRule{{Network: network, Action: action}}

	const (
		header = "# Written by unbound-manager. A change through the API rewrites this file.\n"
		zone   = "stub-zone:\n  name: \"corp.lantern\"\n  stub-addr: 192.0.2.1\n  stub-addr: 2001:db8::1\n"
		server = "server:\n  access-control: 2001:db8::/32 allow\n"
	)

	assert.Equal(t, header, string(conf.Settings{}.Render()))
	assert.Equal(t, header+zone, string(conf.Settings{StubZones: zones}.Render()))
	assert.Equal(t, header+server, string(conf.Settings{AccessControl: rules}.Render()))
	assert.Equal(t, header+server+zone, string(conf.Settings{AccessControl: rules, StubZones: zones}.Render()))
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
