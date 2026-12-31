# unbound-manager

A small HTTPS API for changing specific settings of an [Unbound](https://nlnetlabs.nl/projects/unbound/) DNS resolver, without a shell or root on its host.

There is no code yet. The API is defined in [api/openapi.yaml](api/openapi.yaml), and the
requirements are in the
[open epics](https://github.com/gringolito/unbound-manager/issues?q=is%3Aissue+label%3Atype%3Aepic).

Check the specification with:

```sh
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
