# Coding standards

These are the judgement calls a reviewer checks in every change. Rules a tool already enforces live
in that tool, such as `golangci-lint`, and are not repeated here.

## Changing Unbound

### Request text never reaches a configuration file

A line break or a quote in a zone name could add a directive to Unbound's configuration. The HTTP
layer parses each value into a type that can only hold a valid one, such as `netip.Prefix` or a zone
name type, and the code that renders files accepts only those types. A renderer that takes a
`string` from a request is a bug, even when a validator ran before it.

### Commands run without a shell

Run Unbound's tools with `exec.CommandContext` and one argument per value. Don't build a command
line, and don't call `sh -c`. Every command has a deadline, so an Unbound that hangs can't block the
service.

### Files are replaced whole

Write the new content to a temporary file in the same directory, set its mode, sync it and rename it
over the old one. A crash then leaves either the old file or the new one. Three details matter here:

- Set the mode explicitly, whatever the umask. Unbound exits on reload when it can't read a file.
- Give the temporary file a name that the `include` pattern in Unbound's configuration doesn't
  match.
- Open the managed directory with `os.OpenRoot` and reach every file through it, so that neither a
  name nor a symlink can lead outside.

### A change finishes or is undone

Once a change starts writing files, it no longer depends on the client waiting for it. Run it on
`context.WithoutCancel` with its own deadline, so that a dropped connection can't stop it between
the write and the reload, or in the middle of a rollback.

### Success is checked, not assumed

`unbound-checkconf` and `reload` can both succeed just before Unbound exits. Report success only
after Unbound has answered with the new configuration.

## Tests

### The expected value is independent of the code under test

A test's expected value comes from somewhere other than the code it checks: a literal, data the test
wrote itself, or a file recorded from a real Unbound. If both sides of an assertion come from the
same production function, such as a file compared with the output of the renderer that wrote it, the
test passes whatever that function does.

### Unbound's behavior is tested on Unbound

A fake of `unbound-control` shows that the service calls it, and not that DNS works. Behavior that
depends on Unbound, such as reloads, rollbacks and cache handling, is tested against a real one, by
sending it DNS queries. Fakes are for failures that are hard to cause for real.

### Tests run with the race detector

The everyday test command is `go test -race ./...`, on a developer's machine and in CI. Keep the
tests that need no server fast enough for that.

### File handling is tested on a real disk

File modes, renames and symlinks are what can stop Unbound, and an in-memory filesystem doesn't
treat them the way a disk does. Tests of that code write to `t.TempDir()`. Code that only decides
what goes in a file needs no filesystem at all.

### Moved tests keep their assertions

When code moves, its tests move with it and keep every assertion. They can be strengthened in the
same change. Dropping or loosening an assertion needs a reason in the pull request. Compare the old
and new tests of moved code.

### Assert the whole list

When a response or result carries a list, such as error details or the servers of a stub zone,
assert its length and every entry, not only the first. A test that only checked `errors[0]` lets a
duplicated error detail through.

### Refactors keep failure statuses

A change that moves an operation or its error mapping keeps the status code and error details of
every failure the old code mapped: missing scope, invalid input, unknown or duplicate entries, a
change Unbound rejected. Make sure handler tests cover those failures before the move, so a status
that silently becomes a 500 fails a test.

### Cases that share a body share a table

When several cases run the same steps on different inputs, write them as a table and run each row
with `t.Run` under a name that says what the case covers. A failure then names its case, and a new
case is one more row. Cases whose setup or assertions differ stay separate tests.

```go
func TestParseZoneName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		input   string
		wantErr bool
	}{
		{name: "trailing dot", input: "example.com."},
		{name: "line break", input: "example.com\nserver:", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := ParseZoneName(tt.input)
			assert.Equal(t, tt.wantErr, err != nil, "error: %v", err)
		})
	}
}
```

### Fakes are written by hand

A test double is a small hand-written type that satisfies the consumer's interface. Do not add mock
generators or BDD frameworks: a generated mock pins the calls the code makes rather than what it
does, and a test should read as plain Go.

### Tests wait on events, not on time

A test does not sleep to give a goroutine time to run. That passes on a fast machine and flakes on a
slow one. Wait on the event itself: a channel, `require.Eventually` on a condition, or a helper that
polls for the state the test expects. Code whose behavior depends on timers or timeouts is tested
inside `testing/synctest`, whose fake clock makes the wait instant and exact.

```go
func TestTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()

		synctest.Sleep(2 * time.Second) // instant: advances the fake clock, then waits for it to settle
		require.ErrorIs(t, ctx.Err(), context.DeadlineExceeded)
	})
}
```

HTTP code tested this way talks to `httptest.NewTestServer`, which runs in memory. A real socket
keeps the fake clock from advancing.

### Large fixtures live in `testdata`

Recorded responses, golden outputs and other inputs too large to read inline go in a `testdata`
directory next to the test. The Go tool ignores that directory when it builds packages.

### Assertion helpers call `t.Helper()`

A helper that can fail the test calls `t.Helper()`, so the failure points at the line that called it
rather than at a line inside the helper.

### No forwarding-only helpers

A test helper that only calls `t.Helper()` and passes its arguments to another helper adds a name
and nothing else.

## Go code

### Clear beats clever

Write the version a reader follows on the first pass. Handle errors and edge cases first and return,
so the main path runs down the left margin with no `else`. A function whose control flow needs a
second reading needs rewriting.

```go
func loadConfig(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("config: read %s: %w", path, err)
	}

	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return Config{}, fmt.Errorf("config: parse %s: %w", path, err)
	}

	return cfg, nil
}
```

### Code has to be needed

Before writing something new, stop at the first of these that solves the problem: leaving it out,
code already in this repository, the standard library, the Go toolchain or the platform, a module
already in `go.mod`. Write what remains in its smallest form, without a factory for one type or a
setting that nobody changes.

This shortens the solution and leaves the checks alone. Validation of outside input, error handling,
cleanup and tests stay.

When the small version has a known limit, a comment says so where the limit is:

```go
// yagni: reads every managed file on each request; cache them if reads get slow.
```

### Fixes go where every caller passes

A bug report names one path to the problem. Look at every caller of the function before changing it.
One fix in the shared code also covers the callers nobody reported, which a guard at the reported
call site doesn't.

### Packages are flat and named for what they do

The service is one program, so `main.go` sits at the root and there is no `cmd/` or `internal/`. It
starts as few packages. A new one sits one level deep, has a purpose that fits in one sentence, and
doesn't know who calls it. Layers such as `service/` or `repository/` and catch-alls such as
`utils/` don't qualify. Imports point one way, from the HTTP handlers down, and `main` wires the
packages together.

When a package is split, state moves together with the mutex that guards it and the tests that cover
it. If the new package can't be tested on its own, the split isn't finished.
Tests can't import `package main`, so it holds only the code that starts the program.

### Zero values are ready to use

Prefer types whose zero value works without a constructor, as `sync.Mutex` and `bytes.Buffer` do.
Callers then declare and use them without setup code that can be forgotten.

```go
type Counter struct {
	mu    sync.Mutex
	count int
}

func (c *Counter) Inc() {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.count++
}
```

### Interfaces are found, not planned

Start with concrete types. An interface appears when a consumer has to accept more than one
implementation, a test fake included, and the consumer declares it with only the methods it calls.

```go
// Resolver is the part of Unbound's control client that applying a change needs.
type Resolver interface {
	Reload(ctx context.Context) error
}
```

A function accepts the narrowest interface it needs, such as `io.Reader` rather than `*os.File`, and
returns a concrete type, so callers keep every method without a type assertion.

### Generics remove repeated algorithms

Use a type parameter when the same algorithm runs over several concrete types, with a constraint
that states what the algorithm needs: `comparable` for map keys and equality, `cmp.Ordered` for
ordering. Polymorphism is the job of a small interface, so do not build generic repositories,
services or base types. `any` as a constraint means the algorithm needs nothing from the type, not
that the type is still undecided. Write the concrete version first and generalize once the same
logic repeats across three types.

```go
// Good: one algorithm, any ordered type.
func Clamp[T cmp.Ordered](v, lo, hi T) T {
	return min(max(v, lo), hi)
}

// Bad: generics standing in for polymorphism.
type Repository[T any] interface {
	Find(ctx context.Context, id string) (T, error)
	Save(ctx context.Context, entity T) error
}
```

### The standard library comes before a dependency

Before adding a module or writing a helper, check the standard library. `slices`, `maps`, `cmp`,
`iter` and `errors.Join` cover most of what older code pulled in packages for: `cmp.Or` applies a
default, `slices.Sorted(maps.Keys(m))` returns sorted keys, and `errors.Join` replaces `multierr`.
`modernize` flags some hand-written versions; review catches the rest. A new third-party module
needs a reason in the pull request that the standard library does not cover.

```go
cfg.Timeout = cmp.Or(cfg.Timeout, 30*time.Second)
keys := slices.Sorted(maps.Keys(zones))
err := errors.Join(errs...)
```

### Optional settings are functional options

A constructor takes what it requires as parameters and everything optional as `Option` functions,
and sets the defaults itself before applying them.

```go
type Option func(*Client)

func WithUserAgent(ua string) Option {
	return func(c *Client) { c.userAgent = ua }
}

func NewClient(opts ...Option) *Client {
	c := &Client{userAgent: DefaultUserAgent}
	for _, opt := range opts {
		opt(c)
	}

	return c
}
```

### Dependencies are passed in, not reached for

Packages keep no package-level mutable state. Loggers, clients and settings arrive as parameters or
options, and `main` builds them. Two instances can then coexist in one process, and tests that use
them run in parallel. A component that takes a `*slog.Logger` falls back to `slog.Default()` when
given nil.

### Parsing and rendering do no I/O

Code that parses or renders Unbound's configuration works on bytes and values. Its caller reads and
writes the files, runs the commands and reads the clock, and passes the results in. The rules that
decide what ends up in a file can then be tested without a disk or an Unbound.

### Names don't stutter or say Get

A name does not repeat its package: `zone.Name`, not `zone.ZoneName`. Go names carry no `Get`
prefix. A method that returns a field is named after the field, `Name()` rather than `GetName()`. A
lookup that can come back empty says so with `Find`, and returns a sentinel error such as
`ErrNotFound` when there is no match. A name does not borrow its HTTP verb from the endpoint that
calls it.

## Errors and logging

### Wrapped errors say what was being done

Wrap an error with the operation that failed and the values that identify it:
`stubzone: write %s: %w`. The chain of wraps reads as the path to the failure, so it needs no stack
trace. When a caller has to branch on a failure, return a sentinel or typed error it can match with
`errors.Is` or `errors.AsType`.

Declare a sentinel once, at package level, and return that value or wrap it with `%w`. A caller
can't match an `errors.New` written at the return site.

### Handlers return failures, and the HTTP boundary logs them

An error is logged once, where it stops travelling: the HTTP boundary, a background job, or `main`.
Code below that returns it. Logging and returning the same error records one failure several times.

The boundary logs each failed request with its `request_id`, operation, status and token subject: a
5xx at Error with the full text of the error, a 4xx at Warn with the problem detail. A 4xx answers
its problem detail, so its message is written for the client. A 5xx answers only a generic detail
and the `request_id`. There are two exceptions, because the client can't look at the resolver: a
change that Unbound rejected also carries Unbound's own message, and a configuration file that
can't be read is named in the response.

### Log levels match what a reader does with the entry

Debug is internal state that matters only while tracing a problem and may be high volume. Info is a
lifecycle event or an applied change, with the subject of the token that made it. Warn is a problem
the code recovered from, such as a change it rolled back. Error is a failure someone needs to look
at, such as a rollback that failed. Fields shared by a run of entries go on a logger made with
`With`.

### Credentials are never logged

Tokens, keys and the `Authorization` header stay out of logs and errors at every level. Log the
token's subject. A request is logged by its operation and entry, without its headers.

## Concurrency

### Every goroutine has a way to stop

Before starting a goroutine, know what ends it, usually a canceled `context.Context` or a closed
channel. Work that has to outlive the request that started it keeps the request's values without its
cancellation through `context.WithoutCancel`.

### Parallel work has a limit

Work that fans out over a list uses `errgroup` with `SetLimit`, which bounds it and returns the
first error. Don't write a worker pool or a semaphore for it.

### Channels move data, mutexes guard it

When data passes from one goroutine to another, hand it over on a channel so one goroutine owns it
at a time. A mutex is for state that stays in one place and is reached from several goroutines.

## HTTP API

### The specification comes first

A change to the API starts in the OpenAPI document, and the code follows it. Its clients are built
against the document.

### Path parameters are camelCase

Use camelCase for HTTP path parameters, such as `{zoneName}`.

### Failures carry a code

Clients decide what to do from the status and a code from a fixed list, and show the message to
people. Changing or reusing a code breaks clients. Rewording a message doesn't.

### Descriptions are written for API consumers

The specification's readers call the API and don't work on the service, so write for them.

- An operation's description says what it does for a client, and any externally visible side effect.
- A field's description says what it means to a client: purpose, units, format, accepted values.
- Neither mentions implementation details, such as file names, commands or validation order.

### Servers set timeouts and drain on shutdown

Every `http.Server` sets `ReadHeaderTimeout`, `ReadTimeout`, `WriteTimeout` and `IdleTimeout`.
Without them one slow client holds a connection open indefinitely, and `gosec` checks only the
first. A route that needs a shorter limit than `WriteTimeout` uses `http.TimeoutHandler` or a
deadline on the request context.

On a termination signal the server calls `Shutdown`, which stops accepting connections and waits for
in-flight requests to finish. Shutdown gets a fresh context with its own deadline, because the
signal context is already canceled. `ListenAndServeTLS` returns `http.ErrServerClosed` as soon as
Shutdown starts, so the program waits for Shutdown to return before it exits; otherwise in-flight
requests are cut off.

```go
func serve(ctx context.Context, srv *http.Server) error {
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	shutdownDone := make(chan error, 1)

	go func() {
		<-ctx.Done()

		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		shutdownDone <- srv.Shutdown(shutdownCtx)
	}()

	if err := srv.ListenAndServeTLS("", ""); !errors.Is(err, http.ErrServerClosed) {
		return err
	}

	return <-shutdownDone
}
```

## Documentation

### Markdown wraps at 100 columns

Prose in Markdown files wraps at 100 characters. A reviewer then reads the text without scrolling
sideways, and a diff marks the lines that changed instead of a whole paragraph. A list item's
continuation lines are indented to its text. Code blocks, table rows, headings and URLs are exempt
from this limit, because a break changes how they render. When a change edits a paragraph that is
still one long line, rewrap that paragraph.
