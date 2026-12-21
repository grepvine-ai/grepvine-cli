# Agent guide

`gv` is the command-line client for the Grepvine API. This repository is public.

- `cmd/gv`: the CLI.
- `internal/httpapi`: generated from `spec/openapi.json` by `make generate`. Don't edit by hand.
- `skills/grepvine-cli`: the agent skill `gv skills install` copies into an agent's skills directory; `skills/skills.go` embeds it in `gv`. When you change a command or flag it shows, update it in the same change: `TestSkillCommandsExist` checks every `gv` command line in it.
- `.claude-plugin/`: lists the same skill as a Claude Code plugin.
- `spec/`: the API snapshot and its provenance (`source.json`). It is updated from the Grepvine API, not edited here.

## Rules

- Code, comments, commit messages, tests, help text and errors describe only the public API. Never describe how the service is built or stores data. Name only what a user sees: commands, flags, API fields and errors, and their own resources (for example an S3 bucket's storage classes). Review wording in `cmd`, `skills` and `README.md` against this before you finish.
- Errors say what the user can do: fix the input, sign in, slow down, retry.
- Before you finish, run `make verify` and `make verify-generated`.

## Build and release

- `make lint` fails on a Go file without the license header; `make license` adds it.
- CI (`.github/workflows/ci.yml`) also runs gitleaks over every commit, `make test-race`, `goreleaser check` and a snapshot build of every release target.
- A new `spec/` snapshot is committed to `main` from the Grepvine API, which then runs `regenerate.yml`; that workflow regenerates, lints, tests and builds, and commits `internal/httpapi`. CI skips pushes that change only `spec/`.
- Pushing a `v*` tag runs `release.yml`: `make test`, then GoReleaser (`.goreleaser.yaml`) publishes the archives and `checksums.txt` to a GitHub release and updates the `gv` cask in `grepvine-ai/homebrew-tap`.
- `make build` sets only `main.version` (default `dev`); releases also set `main.commit` and `main.commitTime`.
- `pages.yml` publishes `install.sh` when it changes on `main`.
- `CONTRIBUTING.md` is the guide for human contributors.
