# Contributing

Thanks for helping improve `gv`.

## Development

You need Go (the version in `go.mod`) and `make`.

```sh
make test       # run the tests
make lint       # run golangci-lint
make build      # build dist/gv
make verify     # all of the above
```

`internal/httpapi` is generated from the API description in `spec/openapi.json`. Don't edit either one by hand. The snapshot is updated from the Grepvine API: an update commits the new `spec/` and then runs the **Regenerate the API client** workflow, which regenerates, lints, tests and builds, and commits `internal/httpapi` only if all of that passes. Locally, `make generate` regenerates the client. CI fails when the generated code is out of date (`make verify-generated`).

## Smoke test

`scripts/smoke.sh` runs `gv` against a live Grepvine service: it creates an index, uploads, searches, reads, syncs and deletes, checks each result, and deletes the index. The **Smoke test** workflow installs a released `gv` with `install.sh` and runs the script against production after every release, and on demand:

```sh
gh workflow run smoke.yml --ref main                  # the latest release
gh workflow run smoke.yml --ref main -f version=v0.4.0
```

To run it with the `gv` you built, sign in (or set `GREPVINE_AGENT_SECRET`), name an organization kept for testing, and run:

```sh
GREPVINE_ORGANIZATION=my-test-org make smoke
```

The script works in an index named `gv-smoke-…` and deletes older indexes with that prefix, so never use an organization that has indexes of its own under it. When you add a command or change what one prints, extend the script in the same change.

## Pull requests

- Keep each change focused, and add or update tests for behavior you change.
- `make verify` must pass.
- Error messages and help text should tell the user what to do next: fix the input, sign in, retry.

## Reporting bugs

Open an issue with the `gv --version` output, the command you ran and what happened. Report security issues privately, as described in [SECURITY.md](SECURITY.md).
