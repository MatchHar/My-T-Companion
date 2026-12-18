# Contributing

Bug reports and focused pull requests are welcome. Never include credentials,
`.env` files, VINs, vehicle locations, database exports, or production logs.

Before opening a pull request:

1. Update or add tests for behavior changes.
2. Run `go test ./...`, `go vet ./...`, and the shell syntax checks documented
   in the README.
3. Keep the PostgreSQL connection read-only and port 8083 localhost-only.
4. Do not add inferred vehicle events or estimated battery/range data.
5. Explain compatibility and rollback impact.

Use GitHub private vulnerability reporting for security issues.

## First change

Use the Go version in [go.mod](go.mod). A normal checkout is enough for the
documentation checks. Run from the repository root with Bash and Go.

```sh
scripts/verify-documentation-parity.sh
go test -count=1 -run '^TestPublicGuides$' .
go test -count=1 ./...
go vet ./...
go test -race ./...
```

The guide test checks local links and documented owner paths against the Go
router. It does not contact a vehicle. SQL integration tests require an
isolated PostgreSQL fixture. Use the disposable loopback configuration in
[CI](.github/workflows/ci.yml). A skipped fixture is not a passing database
check. Never point a test at a live TeslaMate instance.

For a new endpoint, document authentication, units, timestamps, pagination,
missing values and fallback behavior. Update all three README files and the
relevant guide. Include a synthetic example for older servers. For a UI
report, first distinguish the My T client from Companion and use demo data.

## Review and release

Open a focused pull request against main. Describe how to reproduce the
problem before the change and verify it afterwards. CI checks secrets, tests,
CodeQL and the release archive. A merged change is not a tagged release.
Use the [release checklist](PUBLIC_RELEASE_CHECKLIST.md) for publication.
See the [security policy](SECURITY.md) for private disclosure.
