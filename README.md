# gv: the Grepvine CLI

`gv` searches and manages your [Grepvine](https://grepvine.ai) organizations, indexes and documents from the terminal.

## Install

On macOS or Linux, install the latest release into `~/.local/bin`:

```sh
curl -fsSL https://get.grepvine.ai/install.sh | sh
```

The script downloads the archive for your platform from the [releases](https://github.com/grepvine-ai/grepvine-cli/releases) page and checks it against `checksums.txt` before installing. Pass `--version` to install a specific release, or `--bin-dir` to install somewhere else:

```sh
curl -fsSL https://get.grepvine.ai/install.sh | sh -s -- --version v0.1.1 --bin-dir ~/bin
```

With Homebrew on macOS or Linux:

```sh
brew install grepvine-ai/tap/gv
```

With Go 1.27 or later:

```sh
go install github.com/grepvine-ai/grepvine-cli/cmd/gv@latest
```

Or download an archive for your platform from the [releases](https://github.com/grepvine-ai/grepvine-cli/releases) page, check it against `checksums.txt`, and put `gv` on your `PATH`.

## Sign in

```sh
gv login
```

`gv login` opens a browser so you can approve this device. The key it saves asks to search, read, write and manage every index you can reach, and to create indexes, for 90 days (`--expires never` for a key that works until it is revoked); ask for less or more with `--org`, `--index` (or `--no-indexes`), `--permission` and `--expires`, and change it in the browser before you approve. A key never does more than your role allows. If the browser doesn't open, copy the printed URL into one. The API key is saved in `~/.grepvine/config.yaml`, or in the file you pass with `--config` or set in `GREPVINE_CONFIG`. You can also set `GREPVINE_API_KEY` instead, or `GREPVINE_AGENT_SECRET` to run as an [agent](#agents), and `GREPVINE_API_ENDPOINT` to use a different endpoint. `gv whoami` shows who you are signed in as, and `gv logout` removes the saved key.

`gv config` shows and changes the configuration file. `gv config ls` lists each setting with the value `gv` uses and where it comes from: an environment variable, the file or the default. API keys are shown only in part.

```sh
gv config ls
gv config get endpoint
gv config set endpoint https://api.grepvine.ai
gv config set api_key - < ci.key     # read the value from standard input
gv config unset endpoint
```

## Use

The examples use an organization `example` with an index `docs`.

Upload a file, or a directory with `--recursive`:

```sh
gv upload README.md --index example/docs
gv upload --recursive docs --index example/docs
```

The source can also be an S3 object or prefix. `gv` reads it with your AWS credentials:

```sh
gv upload --recursive s3://my-bucket/docs/ --index example/docs
```

Store one document from a file, or from standard input with `-`. Each `--metadata` flag sets one field: `NAME=VALUE` stores a string, and `NAME:TYPE=VALUE` a value of type `string`, `integer`, `number`, `boolean` or `timestamp`:

```sh
gv put example/docs notes/today.md today.md --metadata team=search --metadata pages:integer=3
echo "hello" | gv put example/docs hello.txt -
```

`--metadata-file` reads the metadata as a JSON object, in the API's form, so several calls can share it. A `--metadata` flag adds a field to it or replaces one:

```sh
echo '{"team": "search", "due": {"type": "timestamp", "value": "2026-03-04T05:06:07Z"}}' > team.json
gv put example/docs a.md a.md --metadata-file team.json --metadata pages:integer=3
```

In a JSONL document, each line that is one JSON object is a record, and a search can select records by their fields. Turn it on for an index with `--records auto`, which reads documents named `.jsonl` or `.ndjson` and those that open with mostly JSON lines, or `--records on`, which reads every document. It applies to documents stored afterwards:

```sh
gv index update example/logs --records auto
gv upload app.jsonl --index example/logs
gv search example/logs --record-filter "level = 'error' AND status >= 500"
gv search example/logs timeout --record-filter 'status >= 500'
gv search example/logs timeout --select ts,http.status
```

`--record-filter` has the syntax of `--filter`: `--filter` chooses documents, `--record-filter` the lines within them. The pattern can be left out.

`--select` prints the named fields of each result's line, as one JSON object, in place of the line. It works with any search, whatever the index's `records` setting, and never changes which results are found: a line that is not one JSON object prints `{}`.

Search, list, download and delete documents. `delete` takes one or more keys:

```sh
gv search -F example/docs Grepvine
gv list example/docs --delimiter /
gv get example/docs README.md --output README.copy.md
gv get example/docs README.md --range bytes=0-127
gv delete example/docs README.md notes/today.md hello.txt
```

Keep an index in step with a directory or a git repository. After the first sync, a later sync in a git repository uploads only the files that changed since the last synced commit:

```sh
gv sync docs example/docs
```

Markdown files often begin with a YAML frontmatter block between `---` lines. With `--frontmatter`, `upload` and `sync` search such files from the line after the block, so a search matches the text rather than its header, and store the block's fields as metadata beside `path`, `size` and `mtime`. Search results keep the file's own line numbers. Only `*.md`, `*.mdx`, `*.markdown`, `*.qmd` and `*.Rmd` files are read this way; `--frontmatter-glob` names other patterns. Other files, such as multi-document YAML that also begins with `---`, are uploaded as they are:

```sh
gv sync docs example/docs --frontmatter
gv upload --recursive docs --index example/docs --frontmatter-glob '*.md' --frontmatter-glob '*.txt'
gv search example/docs retention --filter "type = 'table' AND stale_after > CURRENT_DATE"
```

A block counts when its first line is `---`, a later line is `---` or `...`, that closing line ends within the first 64 KiB, and at least one line follows it; otherwise the whole file is searched. Strings, integers and booleans are stored as they are, other numbers as numbers, and dates as timestamps (a date alone is midnight UTC; a quoted date in `stale_after` or a field ending in `.at` counts too). Nested fields are named with dots (`owner.team`), nulls are left out, a list of entries is stored as its count (`sources.count`; `verified` also stores `verified.last_at`), and lists of plain values such as `tags` are not stored yet. A document holds at most 64 metadata fields; when a block has more, `type`, `title`, `description`, `resource`, `status`, `stale_after`, the `generated.*` fields and the counts are kept first. A block that is not valid YAML leaves the file with only its own fields, and a warning. `sync` records the patterns in the index's `sync.frontmatter` tag, and when they change, including turning `--frontmatter` on or off, it uploads the files the old or new patterns match whose fields or search start would change, even if their content did not; other files keep the metadata they have. If such a sync stops partway, the next one compares every file again, whichever setting it asks for.

Two `upload` runs over the same files send the same requests, so an upload that stopped partway can be run again without storing anything twice. A rerun is answered with the earlier result, though, when a document changed some other way in between, including an upload of the same files with another `--frontmatter` setting: switching back with `upload` may leave the documents as the other upload stored them. Use `sync` to change the setting of files that did not change.

Manage indexes, including their Markdown descriptions and key/value tags:

```sh
gv index ls example
gv index info example/docs
gv index create example/handbook --description "Every guide we publish."
gv index update example/docs --description-file DESCRIPTION.md
gv index tag set example/docs env=prod
gv index rm example/handbook
```

Manage organizations and members with `gv org` and `gv member`, and agents with `gv agent` (see [Agents](#agents)). `gv key create` makes an API key you approve in a browser; list and revoke keys, create an organization and transfer its ownership in the console. Run `gv <command> --help` for every flag.

### Default organization

Set `organization` in `~/.grepvine/config.yaml`, or `GREPVINE_ORGANIZATION`, to omit the organization: `docs` then means `example/docs`, and `gv index ls`, `gv org info` and `gv member ls` need no argument. An explicit `ORGANIZATION/INDEX` still wins, and `GREPVINE_ORGANIZATION` wins over the file. `gv config set organization example` saves it for you.

```yaml
organization: example
```

```sh
gv search -F docs Grepvine
gv index ls
```

## Agents

An agent is a named identity for automation in one organization, such as a CI job. Its ceiling, the indexes it reaches and its permissions, bounds everything it does. An agent is named `ORGANIZATION/AGENT`.

```sh
gv agent ls example
gv agent info example/ci-bot
gv agent create example/ci-bot --permission search --permission read --index docs
gv agent update example/ci-bot --permission search --all-indexes
gv agent update example/ci-bot --no-indexes
gv agent manager add example/ci-bot alice
gv agent disable example/ci-bot
gv agent rm example/ci-bot
```

Listing and viewing agents works with any key. Changing them needs a key with the `manage_agents` permission (`gv login --org example --permission manage_agents`), held by one of the agent's managers or an owner or admin.

To work **for you** as the agent, sign in with a key that acts as it. It does what both you and the agent may do:

```sh
gv login --org example --agent ci-bot
```

To work **alone**, a job uses an agent secret. Create one, approve it in the browser, and store it where the job runs. It is printed once, on standard output; standard error shows the agent's client ID, for OAuth libraries that ask for one beside the secret:

```sh
gv agent secret create example/ci-bot --expires 90d > ci-bot.secret
gv agent secret ls example/ci-bot
gv agent secret rm example/ci-bot gvs_k3J9   # by prefix or ID
```

Then set `GREPVINE_AGENT_SECRET` in the job, or `agent_secret` in the configuration file (`gv agent secret create --save` writes it there). `gv` exchanges the secret at the token endpoint for a short-lived agent token, uses that token for every request, and exchanges again 3 minutes before it expires (halfway through a token that lasts less than 6 minutes). The token stays in memory, and the secret is never sent with API requests. The token endpoint accepts the secret in the form body (`client_secret`) or with HTTP Basic authentication, the client ID as the user name; a client ID is optional, but one that is sent must match the secret. `gv` sends it in the body, so the secret is the only value a job needs. `gv` asks for the agent's full permissions and the default token lifetime.

When both an API key and an agent secret are set, the one from the environment wins over the one from the file; two from the same place are refused. `gv login` and `gv agent secret create --save` each replace the other credential in the file, and `gv logout` removes both. To rotate a secret, create a second one, deploy it, and revoke the first: an agent holds at most two.

A request the agent's ceiling does not allow fails with the permission it lacks; ask one of the agent's managers to give it.

## JSON output

Add `--json` to print one JSON object per line, with fields as in the API:

- `search`: one result per line. `matches[].offset` counts bytes from the start of the document; subtract `text_start_offset` to find the match within `text`.
- `list`: one document per line; with `--delimiter`, each common prefix comes first as `{"prefix": ...}`. A document uploaded with `--frontmatter` whose search starts after its frontmatter block has `search_from_line`, the first line a search matches; without it, search starts at line 1.
- `whoami`, and the `org`, `member`, `agent`, `key` and `index` commands: the objects they show.
- `put`: the stored document's `{"key", "revision"}`.
- `delete`: one result per key, in order: `{"key", "revision"}` when deleted, `{"key", "error"}` when not.
- `upload` and `sync`: each document the index refused, as the API reports it, then a last line of totals: `{"uploaded", "bytes", "deleted", "failed"}`. A refused upload stops `sync` before it deletes anything, so one run reports refused uploads or refused deletions, not both.
- `sync --dry-run`: each planned change, as `{"action": "upload"|"delete"|"tag", "key", ...}`. A tag change carries its new `value`, or `null` when the tag is removed.

## Agent skills

`gv` ships a skill that teaches coding agents such as Claude Code and Codex to search, read and update Grepvine indexes with `gv`. Install it once:

```sh
gv skills install
```

This installs it for Claude Code in `~/.claude/skills` and for Codex in `~/.agents/skills`, so every project sees it. To install it in the current git repository instead, where you can commit it for everyone who works on the project:

```sh
gv skills install --scope project                   # .claude/skills and .agents/skills in the repository
gv skills install --agent claude --scope project    # Claude Code only
gv skills install --dir PATH                        # any other skills directory
```

The skill belongs to the `gv` release that installed it, so run `gv skills install` again after you upgrade `gv`. `gv skills ls` shows where it is installed and whether each copy is current. `gv` replaces or removes only a copy that it installed and nobody has changed since; pass `--force` to replace one that was changed. `gv skills uninstall` removes it, and `gv skills show` prints it, for an agent that has no skills directory.

In Claude Code, you can also install the skill as a plugin from this repository:

```text
/plugin install grepvine-cli --marketplace grepvine-ai/grepvine-cli
```

## Shell completion

`gv` completes commands and flags in bash, zsh, fish and PowerShell. Load it in the current session:

```sh
source <(gv completion bash)                          # bash
source <(gv completion zsh)                           # zsh
gv completion fish | source                           # fish
gv completion powershell | Out-String | Invoke-Expression   # PowerShell
```

To load it in every new session, save the script once and start a new shell:

```sh
gv completion bash > $(brew --prefix)/etc/bash_completion.d/gv                 # bash, macOS
gv completion bash > /etc/bash_completion.d/gv                                 # bash, Linux
gv completion zsh > $(brew --prefix)/share/zsh/site-functions/_gv              # zsh, macOS
gv completion zsh > "${fpath[1]}/_gv"                                          # zsh, Linux
gv completion fish > ~/.config/fish/completions/gv.fish                        # fish
```

For PowerShell, add the `Invoke-Expression` line above to your profile. Run `gv completion <shell> --help` for details.

## Build from source

```sh
make build      # dist/gv
make verify     # lint, test and build
```

See [CONTRIBUTING.md](CONTRIBUTING.md).

## License

Apache License 2.0. See [LICENSE](LICENSE) and [NOTICE](NOTICE).
