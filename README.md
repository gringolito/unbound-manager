# unbound-manager

A small HTTPS API for changing specific settings of an [Unbound](https://nlnetlabs.nl/projects/unbound/) DNS resolver, without a shell or root on its host.

The API is defined in [api/openapi.yaml](api/openapi.yaml), and the requirements are in the
[open epics](https://github.com/gringolito/unbound-manager/issues?q=is%3Aissue+label%3Atype%3Aepic).
The service manages stub zones and access control rules so far, and there is no package yet.

## Where the settings are kept

The service keeps its settings in one directory of its own, `/etc/unbound/unbound-manager.d` by
default. The API returns what is in that directory and the service changes nothing outside it.

So the service doesn't set itself up: it creates neither the directory nor the line that makes
Unbound include it. Do both yourself before starting it.

Create the directory, owned by the user that runs the service and readable by Unbound:

```sh
sudo install -d -o unbound-manager -g unbound -m 755 /etc/unbound/unbound-manager.d
```

Then add this line at the **end** of `/etc/unbound/unbound.conf` and reload Unbound:

```
include-toplevel: "/etc/unbound/unbound-manager.d/*.conf"
```

The line has to be in that file itself. The service refuses to start without it.

The service reads the rest of Unbound's configuration to refuse a zone or access control rule that
is already declared there. Make every file and directory that it includes readable by the user that
runs the service. Otherwise creating or changing one fails, and the error names the file.

You can edit the files in the directory by hand. They must be readable by everyone (mode 644), and a
change through the API rewrites the file that holds the entry, without its comments. A file may hold
only:

- `stub-zone:` clauses with `name` and `stub-addr`;
- `server:` clauses with `access-control`.

Put each clause and each setting on a line of its own, with the setting's values on that line in a
form that the API accepts. Unbound is less strict, and takes spellings such as `10.0.0.0/08`, which
the service reports as `unreadable_configuration`.

The service applies access control rules as they are requested, including one that stops a client,
or the resolver's own host, from querying Unbound. Check that the rules you send leave your clients
in. The service itself keeps working, because it talks to Unbound through `unbound-control`.

## How changes are applied

The service applies one change at a time. The others wait for their turn, and one that is still
waiting after 45 seconds fails with `conflicting_change` without writing anything.

While a change is being applied, the service keeps the previous file in `pending-change.json`, in
its directory. If the service stops before Unbound has confirmed the change, the next start puts the
previous file back and reloads Unbound. You don't have to do anything, and you should leave
`pending-change.json` alone. A settings file that you edit by hand in the meantime is kept as you
left it.

If Unbound is stopped at that start, the service waits up to 90 seconds for it before it listens,
and the next change has Unbound load the previous file. If the service can't read
`pending-change.json` or put the file back, it doesn't start, and its log says why.

The service doesn't restart Unbound. Leave that to systemd, or to whatever you run Unbound under: a
change that makes Unbound exit is undone only once Unbound is running again. If it stays down, check
it and start it yourself.

## Running

The service needs no root. Its user has to be in the `unbound` group, to use Unbound's control
socket, which `unbound-control` must be set up to reach.

```sh
unbound-manager -tls-cert server.crt -tls-key server.key -token-key tokens.pub
```

`-token-key` is the PEM public key (RSA, ECDSA or Ed25519) that verifies bearer tokens. The
specification lists the claims a token needs. The service doesn't issue tokens or certificates. Run
`unbound-manager -help` for the other flags.

## Development

```sh
go test -race ./...
golangci-lint run --build-tags=integration
./integration/run.sh # against Ubuntu 24.04's Unbound, in a container
./integration/run.sh latest # against the latest Unbound release, built from source
npx @stoplight/spectral-cli@6.17.1 lint api/openapi.yaml --fail-severity=warn
```

## License

MIT. See [LICENSE](LICENSE).

### On Beer-ware

Poul-Henning Kamp wrote the Beerware License in the 1990s: *if you think this software is worth it,
and we ever meet in person, you can buy me a beer.* It's one of the most honest licenses
ever written.

Beerware isn't OSI-approved. unbound-manager uses MIT instead to make it easier to adopt at work.

The spirit stays, though. If unbound-manager saved you an evening of hand-editing `unbound.conf`,
or just made your DNS a little less of a mess, and we ever happen to meet, you can buy me a beer.
