#!/usr/bin/env bash
# Smoke test: runs the gv on PATH (or $GV) against a live Grepvine service and
# checks that the commands people use every day work end to end.
#
#   GREPVINE_ORGANIZATION=acme GREPVINE_AGENT_SECRET=... scripts/smoke.sh
#
# It needs jq, an organization in GREPVINE_ORGANIZATION, and credentials gv
# reads from the environment or its configuration file, with the search, read,
# write, create_index and manage_index permissions. GREPVINE_API_ENDPOINT
# selects the service; without it gv uses its default.
#
# Each run works in its own index, named gv-smoke-<time>-<random>, and deletes
# it when it ends, whether it passed or not. It also deletes gv-smoke- indexes
# that a run killed before its cleanup left behind more than an hour ago.
# Never point it at an organization that has indexes of its own under that
# prefix.
set -euo pipefail

GV=${GV:-gv}
ORGANIZATION=${GREPVINE_ORGANIZATION:?set GREPVINE_ORGANIZATION to the organization the test may create its index in}
PREFIX=gv-smoke-
INDEX=$ORGANIZATION/$PREFIX$(date -u +%Y%m%d%H%M%S)-$RANDOM
# A word no other document holds, so a search result can only be this run's.
MARKER=smokemarker$RANDOM$RANDOM

work=$(mktemp -d)
created=false
steps=0

cleanup() {
	status=$?
	if [ "$created" = true ]; then
		"$GV" index rm "$INDEX" --force >/dev/null 2>&1 || echo "smoke: could not delete $INDEX" >&2
	fi
	rm -rf "$work"
	if [ "$status" -eq 0 ]; then
		echo "smoke: passed, $steps steps"
	else
		echo "smoke: FAILED at step $((steps)): ${current:-setup}" >&2
	fi
	exit "$status"
}
trap cleanup EXIT

step() {
	steps=$((steps + 1))
	current=$*
	echo "--- $steps. $current"
}

fail() {
	echo "smoke: $*" >&2
	exit 1
}

# expect_status STATUS COMMAND...: the command must exit with STATUS.
expect_status() {
	local want=$1 got=0
	shift
	"$@" >"$work/out" 2>"$work/err" || got=$?
	if [ "$got" -ne "$want" ]; then
		cat "$work/out" "$work/err" >&2
		fail "exit status $got, want $want: $*"
	fi
}

# search_keys ARGS...: the sorted, distinct document keys a search returns.
# No match is an empty list, not a failure.
search_keys() {
	local got=0
	"$GV" search "$INDEX" "$@" --json >"$work/search" || got=$?
	if [ "$got" -ne 0 ] && [ "$got" -ne 1 ]; then
		fail "search $* exited with status $got"
	fi
	jq -r .key "$work/search" | sort -u | paste -sd, -
}

# expect_search WANT ARGS...: the search must return exactly these keys.
expect_search() {
	local want=$1 got
	shift
	got=$(search_keys "$@")
	[ "$got" = "$want" ] || fail "search $*: got keys '$got', want '$want'"
}

step "gv runs and reaches the service"
"$GV" --version
"$GV" org info "$ORGANIZATION" --json | jq -e --arg name "$ORGANIZATION" '.name == $name' >/dev/null

step "delete indexes that earlier runs left behind"
cutoff=$(($(date -u +%s) - 3600))
"$GV" index ls "$ORGANIZATION" --prefix "$PREFIX" --json |
	jq -r --argjson cutoff "$cutoff" 'select((.created_at | fromdateiso8601) < $cutoff) | .name' |
	while read -r stale; do
		echo "deleting $ORGANIZATION/$stale"
		"$GV" index rm "$ORGANIZATION/$stale" --force
	done

step "create an index with a description and a tag"
"$GV" index create "$INDEX" --description "gv smoke test; safe to delete." --tag purpose=smoke
created=true
"$GV" index info "$INDEX" --json >"$work/info"
jq -e '.state == "ready" and .tags.purpose == "smoke" and (.description | startswith("gv smoke test"))' "$work/info" >/dev/null ||
	fail "index info does not show the new index: $(cat "$work/info")"
"$GV" index ls "$ORGANIZATION" --prefix "$PREFIX" --json | jq -e -s --arg name "${INDEX#*/}" 'any(.name == $name)' >/dev/null ||
	fail "index ls does not list ${INDEX#*/}"

step "upload a directory"
tree=$work/tree
mkdir -p "$tree/src" "$tree/docs"
printf 'package main\n\n// %s alpha\nfunc fooHandler() {}\n' "$MARKER" >"$tree/src/main.go"
printf '# Guide\n\nFirst line.\nThe %s beta line.\nLast line.\n' "$MARKER" >"$tree/docs/guide.md"
printf 'nothing to see here\n' >"$tree/docs/plain.txt"
"$GV" upload "$tree" --recursive --index "$INDEX" --json >"$work/upload"
jq -e -s 'last | .uploaded == 3 and .failed == 0' "$work/upload" >/dev/null || fail "upload report: $(cat "$work/upload")"

step "search finds the upload at once"
expect_search docs/guide.md,src/main.go -F "$MARKER"
expect_search src/main.go 'func \w+Handler\('
expect_search docs/guide.md -F -i "$(tr '[:lower:]' '[:upper:]' <<<"$MARKER") BETA"
expect_search docs/guide.md -F "$MARKER" --filter "path STARTSWITH 'docs/'"
expect_search src/main.go -F "$MARKER" --max-results 1 --filter "path STARTSWITH 'src/'"
"$GV" search "$INDEX" -F "$MARKER beta" -C 1 --json >"$work/context"
grep -q 'First line.' "$work/context" && grep -q 'Last line.' "$work/context" || fail "search -C 1 returned no context: $(cat "$work/context")"
"$GV" search "$INDEX" -F "$MARKER" >"$work/text"
grep -q "$MARKER" "$work/text" || fail "text search output lacks the match"

step "a search with no match exits with status 1"
expect_status 1 "$GV" search "$INDEX" -F "absent$MARKER" --json
[ ! -s "$work/out" ] || fail "a search with no match printed: $(cat "$work/out")"

step "list documents"
[ "$("$GV" list "$INDEX" --json | jq -r .key | sort | paste -sd, -)" = docs/guide.md,docs/plain.txt,src/main.go ] || fail "list does not show the three documents"
[ "$("$GV" list "$INDEX" --delimiter / --json | jq -r .prefix | sort | paste -sd, -)" = docs/,src/ ] || fail "list --delimiter does not fold the keys"
[ "$("$GV" list "$INDEX" --prefix docs/ --json | jq -s length)" = 2 ] || fail "list --prefix docs/ does not show two documents"

step "get a document, whole and by range"
"$GV" get "$INDEX" docs/guide.md -o "$work/guide.md"
cmp "$work/guide.md" "$tree/docs/guide.md" || fail "get returned different content"
[ "$("$GV" get "$INDEX" docs/guide.md --range bytes=0-6)" = "# Guide" ] || fail "get --range returned the wrong bytes"

step "put a document with metadata, then replace it only if unchanged"
printf 'a note about %s gamma\n' "$MARKER" >"$work/note.txt"
revision=$("$GV" put "$INDEX" notes/one.txt "$work/note.txt" -m team=search -m priority:integer=3 --if-absent --json | jq -r .revision)
[ -n "$revision" ] && [ "$revision" != null ] || fail "put printed no revision"
expect_search notes/one.txt -F "$MARKER gamma" --filter "team = 'search'"
expect_status 2 "$GV" put "$INDEX" notes/one.txt "$work/note.txt" --if-absent
printf 'a note about %s delta\n' "$MARKER" >"$work/note.txt"
"$GV" put "$INDEX" notes/one.txt - --if-match "$revision" <"$work/note.txt" >/dev/null
expect_search notes/one.txt -F "$MARKER delta"
expect_search "" -F "$MARKER gamma"

step "upload records"
printf '{"key":"records/1","content":"%s epsilon","metadata":{"kind":"record"}}\n{"key":"records/2","content":"%s zeta"}\n' "$MARKER" "$MARKER" >"$work/records.ndjson"
"$GV" upload "$work/records.ndjson" --records --index "$INDEX" --json >"$work/upload"
jq -e -s 'last | .uploaded == 2 and .failed == 0' "$work/upload" >/dev/null || fail "records upload report: $(cat "$work/upload")"
expect_search records/1 -F "$MARKER" --filter "kind = 'record'"

step "delete documents"
"$GV" delete "$INDEX" notes/one.txt records/1 records/2 --json >/dev/null
expect_search "" -F "$MARKER delta"
expect_status 2 "$GV" get "$INDEX" notes/one.txt

step "sync a changed directory"
rm "$tree/docs/plain.txt"
printf 'package main\n\n// %s eta\n' "$MARKER" >"$tree/src/main.go"
printf 'new file %s theta\n' "$MARKER" >"$tree/docs/new.md"
"$GV" sync "$tree" "$INDEX" --dry-run --json >"$work/plan"
[ "$(jq -r 'select(.action == "delete") | .key' "$work/plan")" = docs/plain.txt ] || fail "sync --dry-run plan: $(cat "$work/plan")"
[ "$("$GV" list "$INDEX" --json | jq -s length)" = 3 ] || fail "sync --dry-run changed the index"
"$GV" sync "$tree" "$INDEX" --json >"$work/sync"
jq -e -s 'last | .failed == 0 and .deleted == 1' "$work/sync" >/dev/null || fail "sync report: $(cat "$work/sync")"
[ "$("$GV" list "$INDEX" --json | jq -r .key | sort | paste -sd, -)" = docs/guide.md,docs/new.md,src/main.go ] || fail "the index does not mirror the directory after sync"
expect_search docs/new.md -F "$MARKER theta"
expect_search "" -F "$MARKER alpha"
expect_search "" 'func \w+Handler\('

step "the index counts its documents"
[ "$("$GV" index info "$INDEX" --json | jq .document_count)" = 3 ] || fail "index info does not count three documents"

step "delete the index"
"$GV" index rm "$INDEX" --force
created=false
expect_status 2 "$GV" index info "$INDEX"
