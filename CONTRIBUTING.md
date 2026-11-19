# Contributing

Issues are welcome: bugs, questions and ideas. How rapt works, and why, is in [docs/design.md](docs/design.md); read the part you change first. Security problems go through [SECURITY.md](SECURITY.md), not an issue.

## Pull requests

- Branch off `dev` and open the PR into `dev`. `main` is the stable release.
- You need Go (the version in `go.mod`) and git. Run `make check` (gofmt, `go vet`, the tests with the race detector) before you open the PR. On Windows there is no `make`: run `gofmt -l .` (it must print nothing), `go vet ./...` and `go test ./...`.
- Tests are table-driven and sit next to the code. They never touch your real home: use `t.TempDir()` or set `RAPT_HOME`.
- No new dependencies without an issue first.
- Examples, tests and fixtures use generic names only: Ada and Bora for people, `core-api` and `checkout-web` for projects, `example.com` for hosts. No real company, project or host names, and no personal paths.
- Line endings are LF everywhere (`.gitattributes`).

Contributions are licensed under Apache-2.0, as section 5 of [LICENSE](LICENSE) says.
