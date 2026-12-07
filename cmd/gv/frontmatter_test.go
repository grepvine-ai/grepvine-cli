// Copyright 2026 Treeverse, Inc.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/grepvine-ai/grepvine-cli/internal/httpapi"
)

func TestFrontmatterBlock(t *testing.T) {
	long := "---\n" + strings.Repeat("k: v\n", maxFrontmatterBytes/5) + "---\nbody\n"
	fits := "---\n" + strings.Repeat("x", maxFrontmatterBytes-9) + "\n---\nbody"
	cases := []struct {
		name    string
		content string
		block   string
		line    int
		ok      bool
	}{
		{name: "yaml", content: "---\ntype: table\n---\n# Orders\n", block: "type: table\n", line: 4, ok: true},
		{name: "dots close", content: "---\na: 1\n...\nbody", block: "a: 1\n", line: 4, ok: true},
		{name: "crlf", content: "---\r\na: 1\r\n---\r\nbody\r\n", block: "a: 1\r\n", line: 4, ok: true},
		{name: "trailing blanks", content: "--- \t\na: 1\n---  \nbody", block: "a: 1\n", line: 4, ok: true},
		{name: "bom", content: "\xEF\xBB\xBF---\na: 1\n---\nbody", block: "a: 1\n", line: 4, ok: true},
		{name: "empty block", content: "---\n---\nbody", block: "", line: 3, ok: true},
		{name: "empty line after", content: "---\na: 1\n---\n\n", block: "a: 1\n", line: 4, ok: true},
		{name: "closing line fits the limit", content: fits, block: strings.Repeat("x", maxFrontmatterBytes-9) + "\n", line: 4, ok: true},
		{name: "only frontmatter", content: "---\na: 1\n---\n"},
		{name: "only frontmatter unterminated", content: "---\na: 1\n---"},
		{name: "unclosed", content: "---\na: 1\nbody\n"},
		{name: "fence not on line 1", content: "# Title\n---\na: 1\n---\nbody"},
		{name: "blank line before the fence", content: "\n---\na: 1\n---\nbody"},
		{name: "opening not alone", content: "--- a\n---\nbody"},
		{name: "longer fence", content: "----\na\n---\nbody"},
		{name: "opening only line", content: "---"},
		{name: "empty", content: ""},
		{name: "closing past the limit", content: long},
		{name: "closing line ends past the limit", content: "---\n" + strings.Repeat("x", maxFrontmatterBytes-8) + "\n---\nbody"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			block, line, ok := frontmatterBlock([]byte(test.content))
			if ok != test.ok || line != test.line || string(block) != test.block {
				t.Fatalf("frontmatterBlock = (%q, %d, %v), want (%q, %d, %v)", block, line, ok, test.block, test.line, test.ok)
			}
		})
	}
}

func TestReadFrontmatterHeadSeesALineAfterABlockAtTheLimit(t *testing.T) {
	fits := "---\n" + strings.Repeat("x", maxFrontmatterBytes-9) + "\n---\n"
	for _, test := range []struct {
		content string
		ok      bool
	}{{fits + "body\n" + strings.Repeat("more\n", 100), true}, {fits, false}} {
		head, err := readFrontmatterHead(strings.NewReader(test.content))
		if err != nil {
			t.Fatal(err)
		}
		if len(head) > maxFrontmatterBytes+1 {
			t.Fatalf("read %d bytes", len(head))
		}
		if _, _, ok := frontmatterBlock(head); ok != test.ok {
			t.Fatalf("block found = %v, want %v", ok, test.ok)
		}
	}
}

// describe renders extracted fields the way a listing compares them.
func describe(fields []frontmatterField) map[string]string {
	described := map[string]string{}
	for _, field := range fields {
		described[field.name] = comparableMetadata(taggedMetadataValue(field.value))
	}
	return described
}

func TestExtractFrontmatterMapsYAMLToMetadata(t *testing.T) {
	content := `---
type: table
title: Orders
rows: 42
public: true
ratio: 0.5
big: 99999999999999999999
created: 2026-01-02
updated: 2026-01-02T03:04:05+02:00
stale_after: "2026-06-30"
quoted_date: "2026-06-30"
nothing: ~
owner:
  team: data
  lead:
    name: Ana
generated:
  by: okf
  at: "2026-03-04"
tags: [a, b]
aliases: []
sources:
  - url: https://example.com/a
  - url: https://example.com/b
verified:
  - by: ana
    at: 2026-02-01
  - by: ben
    at: "2026-02-10T08:00:00Z"
  - by: cy
"bad name": 1
9lives: 2
---
# Orders
`
	var warnings []string
	config := &frontmatterConfig{globs: defaultFrontmatterGlobs}
	result := config.extractFrontmatter("orders.md", []byte(content), nil, func(message string) { warnings = append(warnings, message) })
	if result.firstLine != 34 {
		t.Fatalf("first line = %d", result.firstLine)
	}
	want := map[string]string{
		"type":             "string:table",
		"title":            "string:Orders",
		"rows":             "integer:42",
		"public":           "boolean:true",
		"ratio":            "number:0.5",
		"big":              "number:1e+20",
		"created":          "timestamp:2026-01-02T00:00:00Z",
		"updated":          "timestamp:2026-01-02T01:04:05Z",
		"stale_after":      "timestamp:2026-06-30T00:00:00Z",
		"quoted_date":      "string:2026-06-30",
		"owner.team":       "string:data",
		"owner.lead.name":  "string:Ana",
		"generated.by":     "string:okf",
		"generated.at":     "timestamp:2026-03-04T00:00:00Z",
		"sources.count":    "integer:2",
		"verified.count":   "integer:3",
		"verified.last_at": "timestamp:2026-02-10T08:00:00Z",
	}
	if got := describe(result.fields); !mapsEqual(got, want) {
		t.Fatalf("fields =\n%v\nwant\n%v", got, want)
	}
	joined := strings.Join(warnings, "\n")
	for _, expected := range []string{"lists of plain values", `"bad name"`, `"9lives"`} {
		if !strings.Contains(joined, expected) {
			t.Fatalf("warnings %q do not mention %s", joined, expected)
		}
	}
	// The list warning appears once per command, not once per file.
	warnings = nil
	config.extractFrontmatter("again.md", []byte(content), nil, func(message string) { warnings = append(warnings, message) })
	if strings.Contains(strings.Join(warnings, "\n"), "lists of plain values") {
		t.Fatalf("the list warning repeated: %q", warnings)
	}
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for key, value := range a {
		if other, ok := b[key]; !ok || other != value {
			return false
		}
	}
	return true
}

func TestExtractFrontmatterKeepsTheFileMetadata(t *testing.T) {
	var warnings []string
	result := (&frontmatterConfig{}).extractFrontmatter("a.md", []byte("---\npath: elsewhere\nsize: 1\ntitle: A\n---\nbody\n"), nil, func(message string) { warnings = append(warnings, message) })
	if got := describe(result.fields); !mapsEqual(got, map[string]string{"title": "string:A"}) {
		t.Fatalf("fields = %v", got)
	}
	if len(warnings) != 2 || !strings.Contains(warnings[0], "path") || !strings.Contains(warnings[1], "size") {
		t.Fatalf("warnings = %q", warnings)
	}
	file := uploadFile{key: "a.md", size: 20, mtime: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), frontmatter: &frontmatterConfig{}}
	metadata, searchFrom := describeUpload(file, []byte("---\npath: elsewhere\ntitle: A\n---\nbody\n"), func(string) {})
	if !searchFrom || len(metadata) != 4 {
		t.Fatalf("metadata = %v, search from frontmatter = %v", metadata, searchFrom)
	}
	if value, _ := metadata["path"].GetString(); value != "a.md" {
		t.Fatalf("path = %q", value)
	}
}

func TestExtractFrontmatterWithInvalidYAMLKeepsOnlyTheSearchStart(t *testing.T) {
	for _, content := range []string{"---\ntitle: [unclosed\n---\nbody\n", "---\n- a\n- b\n---\nbody\n"} {
		var warnings []string
		result := (&frontmatterConfig{}).extractFrontmatter("a.md", []byte(content), nil, func(message string) { warnings = append(warnings, message) })
		if len(result.fields) != 0 || result.firstLine == 1 || len(warnings) != 1 || !strings.Contains(warnings[0], "only the file's own metadata") {
			t.Fatalf("%q: result = %+v, warnings = %q", content, result, warnings)
		}
	}
	result := (&frontmatterConfig{}).extractFrontmatter("a.md", []byte("# no block\n"), nil, func(message string) { t.Fatalf("warned: %s", message) })
	if result.firstLine != 1 || len(result.fields) != 0 {
		t.Fatalf("result = %+v", result)
	}
}

func TestLimitFrontmatterFieldsKeepsTheDescriptiveFieldsFirst(t *testing.T) {
	var fields []frontmatterField
	for i := range 70 {
		fields = append(fields, frontmatterField{name: fmt.Sprintf("extra%02d", i), value: httpapi.NewStringMetadataValue("x")})
	}
	for _, name := range []string{"sources.count", "generated.by", "stale_after", "status", "resource", "description", "title", "type"} {
		fields = append(fields, frontmatterField{name: name, value: httpapi.NewStringMetadataValue("x")})
	}
	base := fileMetadata(uploadFile{key: "a.md", size: 1, mtime: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)})
	kept, dropped := limitFrontmatterFields(fields, base)
	if len(kept) != maxMetadataFields-len(fileMetadataFields) {
		t.Fatalf("kept %d fields", len(kept))
	}
	var names []string
	for _, field := range kept {
		names = append(names, field.name)
	}
	wantFirst := []string{"type", "title", "description", "resource", "status", "stale_after", "generated.by", "sources.count", "extra00", "extra01"}
	if !slices.Equal(names[:len(wantFirst)], wantFirst) || names[len(names)-1] != "extra52" {
		t.Fatalf("kept = %v", names)
	}
	if len(dropped) != 17 || dropped[0] != "extra53" || dropped[16] != "extra69" {
		t.Fatalf("dropped = %v", dropped)
	}

	// The 64 KiB limit drops the fields that come last.
	big := strings.Repeat("y", 8000)
	fields = nil
	for i := range 10 {
		fields = append(fields, frontmatterField{name: fmt.Sprintf("long%d", i), value: httpapi.NewStringMetadataValue(big)})
	}
	kept, dropped = limitFrontmatterFields(fields, base)
	if len(kept) != 8 || len(dropped) != 2 || dropped[0] != "long8" {
		t.Fatalf("kept %d, dropped %v", len(kept), dropped)
	}
	// What is kept fits the limit with the file's own fields, as JSON in
	// either form, and a longer path leaves less room.
	metadata := mergeFrontmatter(maps.Clone(base), kept)
	tagged := map[string]httpapi.TaggedMetadataValue{}
	for name, value := range metadata {
		tagged[name] = taggedMetadataValue(value)
	}
	for _, form := range []any{metadata, tagged} {
		if encoded, err := json.Marshal(form); err != nil || len(encoded) > maxMetadataBytes {
			t.Fatalf("metadata is %d bytes (%v)", len(encoded), err)
		}
	}
	longPath := fileMetadata(uploadFile{key: strings.Repeat("p", 1000) + ".md", size: 1})
	big = strings.Repeat("y", 8130)
	fields = nil
	for i := range 8 {
		fields = append(fields, frontmatterField{name: fmt.Sprintf("long%d", i), value: httpapi.NewStringMetadataValue(big)})
	}
	if kept, _ := limitFrontmatterFields(fields, base); len(kept) != 8 {
		t.Fatalf("kept %d beside a short path", len(kept))
	}
	if kept, _ := limitFrontmatterFields(fields, longPath); len(kept) != 7 {
		t.Fatalf("kept %d beside a long path", len(kept))
	}
}

func TestExtractFrontmatterStopsOnAliasCycles(t *testing.T) {
	for _, content := range []string{
		"---\nbase: &x\n  b: 1\n  <<: *x\ntitle: T\n---\nbody\n",
		"---\nbase: &x\n  b: 1\n  self: *x\ntitle: T\n---\nbody\n",
		"---\n<<: &x\n  title: T\n  <<: [*x, *x]\n---\nbody\n",
	} {
		var warnings []string
		result := (&frontmatterConfig{}).extractFrontmatter("a.md", []byte(content), nil, func(message string) { warnings = append(warnings, message) })
		if got := describe(result.fields); got["title"] != "string:T" {
			t.Fatalf("%q: fields = %v", content, got)
		}
		if !strings.Contains(strings.Join(warnings, "\n"), "refers to itself") {
			t.Fatalf("%q: warnings = %q", content, warnings)
		}
	}
}

func TestExtractFrontmatterBoundsAliasExpansion(t *testing.T) {
	// Each level names the one before it ten times: a few hundred bytes that
	// would expand to billions of values.
	var block strings.Builder
	block.WriteString("---\na0: &a0 {x: 1, y: 2}\n")
	for level := 1; level <= 9; level++ {
		fmt.Fprintf(&block, "a%d: &a%d {", level, level)
		for i := range 10 {
			if i > 0 {
				block.WriteString(", ")
			}
			fmt.Fprintf(&block, "k%d: *a%d", i, level-1)
		}
		block.WriteString("}\n")
	}
	block.WriteString("---\nbody\n")
	var warnings []string
	result := (&frontmatterConfig{}).extractFrontmatter("a.md", []byte(block.String()), nil, func(message string) { warnings = append(warnings, message) })
	if len(result.fields) != 0 || result.firstLine == 1 || len(warnings) != 1 || !strings.Contains(warnings[0], "too many times") {
		t.Fatalf("fields %d, first line %d, warnings %q", len(result.fields), result.firstLine, warnings)
	}
}

func TestExtractFrontmatterLetsExplicitFieldsWinOverMerges(t *testing.T) {
	content := `---
defaults: &defaults
  status: draft
  owner: data
other: &other
  status: stale
  team: search
first:
  <<: *defaults
  status: published
second:
  status: published
  <<: *defaults
both:
  <<: [*defaults, *other]
---
body
`
	result := (&frontmatterConfig{}).extractFrontmatter("a.md", []byte(content), nil, func(message string) { t.Errorf("warned: %s", message) })
	got := describe(result.fields)
	for name, want := range map[string]string{
		"first.status": "string:published", "first.owner": "string:data",
		"second.status": "string:published", "second.owner": "string:data",
		"both.status": "string:draft", "both.owner": "string:data", "both.team": "string:search",
	} {
		if got[name] != want {
			t.Errorf("%s = %q, want %q", name, got[name], want)
		}
	}
	var names []string
	for _, field := range result.fields {
		if strings.HasPrefix(field.name, "first.") {
			names = append(names, field.name)
		}
	}
	// Merged fields take the place of the << key.
	if !slices.Equal(names, []string{"first.owner", "first.status"}) {
		t.Fatalf("first.* in order %v", names)
	}
}

func TestFrontmatterStateTellsSettingsApart(t *testing.T) {
	one, err := newFrontmatterConfig(false, []string{"a,b"})
	if err != nil {
		t.Fatal(err)
	}
	two, err := newFrontmatterConfig(false, []string{"a", "b"})
	if err != nil {
		t.Fatal(err)
	}
	state := parseFrontmatterState("", false)
	if state.changedTo(nil) || !state.changedTo(one) {
		t.Fatal("an index without the tag compares as off")
	}
	begun := state.begin(one, "")
	if got := begun.tagValue(); got != `{"generation":1,"globs":["a,b"],"pending":true}` {
		t.Fatalf("begun tag = %s", got)
	}
	recorded := begun.finished().tagValue()
	if recorded != `{"generation":1,"globs":["a,b"]}` {
		t.Fatalf("tag = %s", recorded)
	}
	parsed := parseFrontmatterState(recorded, true)
	if parsed.changedTo(one) || !parsed.changedTo(two) || !parsed.changedTo(nil) {
		t.Fatal("one pattern with a comma and two patterns compared the same")
	}
	if off := parsed.begin(nil, "").finished().tagValue(); off != `{"generation":2,"globs":[]}` {
		t.Fatalf("off tag = %s", off)
	}

	// An unfinished change counts as a change whatever the setting asked for.
	// Finishing it keeps its generation; going back to the earlier setting
	// takes a new one.
	pending := parseFrontmatterState(parsed.begin(nil, "").tagValue(), true)
	if !pending.changedTo(nil) || !pending.changedTo(one) {
		t.Fatal("an unfinished change did not count as a change")
	}
	if resumed := pending.begin(nil, ""); resumed.Generation != 2 {
		t.Fatalf("resuming took generation %d", resumed.Generation)
	}
	if reverted := pending.begin(one, ""); reverted.Generation != 3 {
		t.Fatalf("going back took generation %d", reverted.Generation)
	}
	if resumed, reverted := pending.begin(nil, "abc"), pending.begin(one, ""); resumed.requestSalt() != pending.begin(nil, "def").requestSalt() || resumed.requestSalt() == reverted.requestSalt() {
		t.Fatal("finishing a change did not keep its requests, or going back reused them")
	}

	// A pending change remembers every setting documents may still hold.
	md, err := newFrontmatterConfig(true, []string{"*.md"})
	if err != nil {
		t.Fatal(err)
	}
	txt, err := newFrontmatterConfig(true, []string{"*.txt"})
	if err != nil {
		t.Fatal(err)
	}
	first := parseFrontmatterState(frontmatterState{Generation: 4, Globs: []string{"*.md"}}.begin(txt, "c1").tagValue(), true)
	if !slices.Equal(first.From, []string{"*.md"}) || first.Commit != "c1" || !first.mayHold("a.md") || !first.mayHold("a.txt") || first.mayHold("a.go") {
		t.Fatalf("first = %+v", first)
	}
	second := first.begin(md, "c2")
	if !slices.Equal(second.From, []string{"*.md", "*.txt"}) || second.Generation != 6 {
		t.Fatalf("second = %+v", second)
	}
	if !slices.Equal(parseFrontmatterState("not json", true).begin(md, "").From, []string{"*"}) || !matchGlobs([]string{"*"}, "deep/dir/any.file") {
		t.Fatal("a tag gv cannot read did not compare every file")
	}
	if unknown := parseFrontmatterState("*.md", true); !unknown.changedTo(nil) || !unknown.changedTo(one) {
		t.Fatal("a tag gv cannot read did not count as a change")
	}
}

func TestFrontmatterGlobs(t *testing.T) {
	config, err := newFrontmatterConfig(true, nil)
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]bool{
		"README.md": true, "docs/guide.MD": true, "a.mdx": true, "b.markdown": true, "c.qmd": true, "d.Rmd": true, "e.rmd": true,
		"deploy/service.yaml": false, "k8s.yml": false, "notes.txt": false, "md": false,
	} {
		if got := config.matches(key); got != want {
			t.Errorf("matches(%q) = %v, want %v", key, got, want)
		}
	}
	custom, err := newFrontmatterConfig(false, []string{"*.txt", "docs/*.yaml"})
	if err != nil {
		t.Fatal(err)
	}
	if !custom.matches("notes.txt") || !custom.matches("docs/a.yaml") || custom.matches("other/a.yaml") || custom.matches("README.md") {
		t.Fatal("custom patterns matched the wrong files")
	}
	if !slices.Equal(custom.sortedGlobs(), []string{"*.txt", "docs/*.yaml"}) {
		t.Fatalf("patterns = %q", custom.sortedGlobs())
	}
	if off, err := newFrontmatterConfig(false, nil); err != nil || off != nil || off.matches("a.md") || len(off.sortedGlobs()) != 0 {
		t.Fatalf("off = %v, %v", off, err)
	}
	if _, err := newFrontmatterConfig(true, []string{"[bad"}); err == nil {
		t.Fatal("an invalid pattern was accepted")
	}
}

// frontmatterUploadServer records the search_from and metadata of every
// document an upload sends, from the batch and the multipart requests alike.
type frontmatterUploadServer struct {
	mu         sync.Mutex
	searchFrom map[string]string
	metadata   map[string]map[string]any
	multipart  map[string]bool
}

func newFrontmatterUploadServer(t *testing.T) (*frontmatterUploadServer, *httptest.Server) {
	recorded := &frontmatterUploadServer{searchFrom: map[string]string{}, metadata: map[string]map[string]any{}, multipart: map[string]bool{}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/objects:batch"):
			scanner := bufio.NewScanner(r.Body)
			scanner.Buffer(make([]byte, 64<<10), 64<<20)
			recorded.mu.Lock()
			for scanner.Scan() {
				var record map[string]any
				if err := json.Unmarshal(scanner.Bytes(), &record); err != nil {
					t.Error(err)
				}
				key, _ := record["key"].(string)
				searchFrom, _ := record["search_from"].(string)
				metadata, _ := record["metadata"].(map[string]any)
				recorded.searchFrom[key], recorded.metadata[key] = searchFrom, metadata
			}
			recorded.mu.Unlock()
			io.WriteString(w, `{"results":[]}`)
		case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/objects"):
			reader, err := r.MultipartReader()
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			var key, searchFrom string
			var metadata map[string]any
			for {
				part, err := reader.NextPart()
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					t.Error(err)
					break
				}
				value, _ := io.ReadAll(part)
				switch part.FormName() {
				case "key":
					key = string(value)
				case "search_from":
					searchFrom = string(value)
				case "metadata":
					if err := json.Unmarshal(value, &metadata); err != nil {
						t.Error(err)
					}
				}
			}
			recorded.mu.Lock()
			recorded.searchFrom[key], recorded.metadata[key], recorded.multipart[key] = searchFrom, metadata, true
			recorded.mu.Unlock()
			io.WriteString(w, `{"key":"`+key+`","revision":"r1"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return recorded, server
}

func TestUploadFrontmatterSendsSearchFromOnlyForMatchingFiles(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"guide.md":           "---\ntitle: Guide\ntags: [a]\n---\n# Guide\n",
		"plain.md":           "# No frontmatter\n",
		"deploy/app.yaml":    "---\nkind: Service\n---\nkind: Deployment\n",
		"notes/binary.md":    "---\ntitle: Binary\n---\n\xff\xfe body\n",
		"notes/other.md":     "---\ntitle: Other\nsources:\n  - a: 1\n---\nbody with [tags]\n",
		"notes/no-block.txt": "---\ntitle: not read\n---\nbody\n",
	})
	// Over the batch content limit, so it is sent on its own and its start is
	// read again for the frontmatter.
	writeFiles(t, root, map[string]string{"large.md": "---\ntitle: Large\n---\n" + strings.Repeat("line\n", (maxBatchContent/5)+1)})
	recorded, server := newFrontmatterUploadServer(t)
	a, stdout, stderr := testApp(t, server.URL+"/v1")
	if err := saveConfig(a.configPath, config{APIKey: "test-key"}); err != nil {
		t.Fatal(err)
	}
	if err := runGv(a, stdout, stderr, "upload", root, "--recursive", "--index", "acme/docs", "--frontmatter"); err != nil {
		t.Fatalf("%v\n%s", err, stderr)
	}
	want := map[string]string{
		"guide.md": "frontmatter", "plain.md": "frontmatter", "notes/binary.md": "frontmatter", "notes/other.md": "frontmatter",
		"deploy/app.yaml": "", "notes/no-block.txt": "",
	}
	for key, searchFrom := range want {
		if got, ok := recorded.searchFrom[key]; !ok || got != searchFrom {
			t.Errorf("%s: search_from = %q (sent %v), want %q", key, got, ok, searchFrom)
		}
	}
	if title := recorded.metadata["large.md"]["title"]; title != "Large" || recorded.searchFrom["large.md"] != "frontmatter" {
		t.Fatalf("large.md metadata = %v", recorded.metadata["large.md"])
	}
	if !recorded.multipart["notes/binary.md"] || !recorded.multipart["large.md"] || recorded.multipart["guide.md"] {
		t.Fatalf("multipart = %v", recorded.multipart)
	}
	if title := recorded.metadata["guide.md"]["title"]; title != "Guide" {
		t.Fatalf("guide.md metadata = %v", recorded.metadata["guide.md"])
	}
	if title := recorded.metadata["notes/binary.md"]["title"]; title != "Binary" {
		t.Fatalf("binary.md metadata = %v", recorded.metadata["notes/binary.md"])
	}
	if count := recorded.metadata["notes/other.md"]["sources.count"]; count != float64(1) {
		t.Fatalf("other.md metadata = %v", recorded.metadata["notes/other.md"])
	}
	if _, ok := recorded.metadata["deploy/app.yaml"]["kind"]; ok || len(recorded.metadata["deploy/app.yaml"]) != 3 {
		t.Fatalf("app.yaml metadata = %v", recorded.metadata["deploy/app.yaml"])
	}
	if strings.Count(stderr.String(), "lists of plain values") != 1 {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestUploadFrontmatterRefusesRecords(t *testing.T) {
	a, stdout, stderr := testApp(t, "http://127.0.0.1:1/v1")
	source := filepath.Join(t.TempDir(), "records.ndjson")
	if err := os.WriteFile(source, []byte(`{"key":"a","content":"b"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := runGv(a, stdout, stderr, "upload", source, "--records", "--index", "acme/docs", "--frontmatter")
	if err == nil || !strings.Contains(err.Error(), "--records") {
		t.Fatalf("err = %v", err)
	}
}

func TestSyncFrontmatterReuploadsWhenTheSettingChanges(t *testing.T) {
	dir, git := gitRepoForTest(t)
	writeFiles(t, dir, map[string]string{
		"guide.md":  "---\ntitle: Guide\n---\n# Guide\n",
		"plain.md":  "# Plain\n",
		"notes.txt": "---\ntitle: not read\n---\nbody\n",
	})
	git("add", ".")
	git("commit", "-q", "-m", "initial")
	stack := newSyncStack()
	a, stdout, stderr := startStack(t, stack)

	if err := runGv(a, stdout, stderr, "sync", dir, "acme/docs"); err != nil {
		t.Fatalf("%v\n%s", err, stderr)
	}
	if _, ok := indexTags(stack)[frontmatterTag]; ok {
		t.Fatal("a sync without --frontmatter recorded the tag")
	}

	// Turning it on uploads only the Markdown file whose stored form changes:
	// plain.md has no block, so it is stored the same way either way.
	stack.putKeys = nil
	if err := runGv(a, stdout, stderr, "sync", dir, "acme/docs", "--frontmatter"); err != nil {
		t.Fatalf("%v\n%s", err, stderr)
	}
	if !slices.Equal(stack.putKeys, []string{"guide.md"}) {
		t.Fatalf("uploaded %v", stack.putKeys)
	}
	if tags := indexTags(stack); tags[frontmatterTag] != `{"generation":1,"globs":["*.Rmd","*.markdown","*.md","*.mdx","*.qmd"]}` {
		t.Fatalf("tags = %v", tags)
	}
	if !stack.frontmatter["guide.md"] || comparableMetadata(stack.metadata["guide.md"]["title"]) != "string:Guide" {
		t.Fatalf("guide.md was stored with %v", stack.metadata["guide.md"])
	}

	// The same setting at the same commit has nothing to do.
	stack.putKeys = nil
	if err := runGv(a, stdout, stderr, "sync", dir, "acme/docs", "--frontmatter"); err != nil {
		t.Fatalf("%v\n%s", err, stderr)
	}
	if len(stack.putKeys) != 0 || !strings.Contains(stderr.String(), "already up to date") {
		t.Fatalf("uploaded %v; stderr %q", stack.putKeys, stderr.String())
	}

	// Turning it off stores guide.md whole again and records the change.
	if err := runGv(a, stdout, stderr, "sync", dir, "acme/docs"); err != nil {
		t.Fatalf("%v\n%s", err, stderr)
	}
	if !slices.Equal(stack.putKeys, []string{"guide.md"}) || stack.frontmatter["guide.md"] {
		t.Fatalf("uploaded %v", stack.putKeys)
	}
	if tag := indexTags(stack)[frontmatterTag]; tag != `{"generation":2,"globs":[]}` {
		t.Fatalf("tag = %s", tag)
	}
}

func TestSyncFrontmatterTogglesAreNotAnsweredByEarlierRequests(t *testing.T) {
	// One file, so the batch a sync sends without --frontmatter is the same
	// bytes each time; the stack answers a repeated key with its first result,
	// as the API does, without storing anything.
	dir, git := gitRepoForTest(t)
	writeFiles(t, dir, map[string]string{"guide.md": "---\ntitle: Guide\n---\n# Guide\n"})
	git("add", ".")
	git("commit", "-q", "-m", "initial")
	stack := newSyncStack()
	a, stdout, stderr := startStack(t, stack)
	for round, flags := range [][]string{nil, {"--frontmatter"}, nil, {"--frontmatter"}, nil} {
		if err := runGv(a, stdout, stderr, append([]string{"sync", dir, "acme/docs"}, flags...)...); err != nil {
			t.Fatalf("round %d: %v\n%s", round, err, stderr)
		}
		if want := len(flags) > 0; stack.frontmatter["guide.md"] != want {
			t.Fatalf("round %d: stored with search_from frontmatter = %v, want %v", round, !want, want)
		}
		if _, ok := stack.metadata["guide.md"]["title"]; ok != (len(flags) > 0) {
			t.Fatalf("round %d: metadata = %v", round, stack.metadata["guide.md"])
		}
	}
}

func TestSyncFrontmatterFinishesAnInterruptedChange(t *testing.T) {
	dir, git := gitRepoForTest(t)
	writeFiles(t, dir, map[string]string{
		"guide.md": "---\ntitle: Guide\n---\nbody\n",
		"other.md": "---\ntitle: Other\n---\nbody\n",
	})
	git("add", ".")
	git("commit", "-q", "-m", "initial")
	stack := newSyncStack()
	a, stdout, stderr := startStack(t, stack)
	if err := runGv(a, stdout, stderr, "sync", dir, "acme/docs"); err != nil {
		t.Fatalf("%v\n%s", err, stderr)
	}

	// The change stops partway: guide.md is stored the new way, other.md is
	// refused, and the sync ends before it moves the tags.
	stack.refuse = map[string]bool{"other.md": true}
	err := runGv(a, stdout, stderr, "sync", dir, "acme/docs", "--frontmatter")
	if err == nil {
		t.Fatal("the sync with a refused document succeeded")
	}
	if !strings.Contains(err.Error(), "--frontmatter change is unfinished") || strings.Contains(err.Error(), "tags were not changed") {
		t.Fatalf("err = %v", err)
	}
	if !stack.frontmatter["guide.md"] {
		t.Fatal("guide.md was not stored with the new setting")
	}
	if tag := indexTags(stack)[frontmatterTag]; tag != `{"generation":1,"globs":["*.Rmd","*.markdown","*.md","*.mdx","*.qmd"],"pending":true,"commit":"`+git("rev-parse", "HEAD")+`"}` {
		t.Fatalf("tag = %s", tag)
	}

	// Going back to the earlier setting at the same commit is not "already up
	// to date": guide.md is stored the old way again.
	stack.refuse = nil
	stack.putKeys = nil
	if err := runGv(a, stdout, stderr, "sync", dir, "acme/docs"); err != nil {
		t.Fatalf("%v\n%s", err, stderr)
	}
	if strings.Contains(stderr.String(), "already up to date") || !slices.Equal(stack.putKeys, []string{"guide.md"}) || stack.frontmatter["guide.md"] {
		t.Fatalf("uploaded %v; guide.md with frontmatter = %v; stderr %q", stack.putKeys, stack.frontmatter["guide.md"], stderr.String())
	}
	if _, ok := stack.metadata["guide.md"]["title"]; ok {
		t.Fatalf("guide.md kept its frontmatter fields: %v", stack.metadata["guide.md"])
	}
	if tag := indexTags(stack)[frontmatterTag]; tag != `{"generation":2,"globs":[]}` {
		t.Fatalf("tag = %s", tag)
	}
	// Now the index matches, and the next sync has nothing to do.
	if err := runGv(a, stdout, stderr, "sync", dir, "acme/docs"); err != nil || !strings.Contains(stderr.String(), "already up to date") {
		t.Fatalf("%v; stderr %q", err, stderr.String())
	}
}

func TestSyncFrontmatterChangeKeepsTheCommitsChanges(t *testing.T) {
	dir, git := gitRepoForTest(t)
	writeFiles(t, dir, map[string]string{"notes.txt": "version one\n", "guide.md": "---\ntitle: Guide\n---\nbody\n"})
	git("add", ".")
	git("commit", "-q", "-m", "initial")
	stack := newSyncStack()
	a, stdout, stderr := startStack(t, stack)
	if err := runGv(a, stdout, stderr, "sync", dir, "acme/docs"); err != nil {
		t.Fatalf("%v\n%s", err, stderr)
	}
	// Same size and modification time: only the commit range shows the change.
	path := filepath.Join(dir, "notes.txt")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	writeFiles(t, dir, map[string]string{"notes.txt": "version two\n"})
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	git("commit", "-q", "-am", "edit")
	stack.putKeys = nil
	if err := runGv(a, stdout, stderr, "sync", dir, "acme/docs", "--frontmatter"); err != nil {
		t.Fatalf("%v\n%s", err, stderr)
	}
	slices.Sort(stack.putKeys)
	if !slices.Equal(stack.putKeys, []string{"guide.md", "notes.txt"}) || stack.objects["notes.txt"] != "version two\n" {
		t.Fatalf("uploaded %v; notes.txt = %q", stack.putKeys, stack.objects["notes.txt"])
	}
}

func TestSyncFrontmatterOutsideGitComparesWhatEachDocumentHolds(t *testing.T) {
	dir := plainDir(t)
	writeFiles(t, dir, map[string]string{"guide.md": "---\ntitle: Guide\n---\nbody\n", "other.md": "---\ntitle: Other\n---\nbody\n"})
	stack := newSyncStack()
	a, stdout, stderr := startStack(t, stack)
	if err := runGv(a, stdout, stderr, "upload", dir, "--recursive", "--index", "acme/docs", "--frontmatter"); err != nil {
		t.Fatalf("%v\n%s", err, stderr)
	}
	// The documents already hold what the sync would send, so turning the
	// setting on in sync uploads nothing; it only records the setting.
	stack.putKeys = nil
	if err := runGv(a, stdout, stderr, "sync", dir, "acme/docs", "--frontmatter"); err != nil {
		t.Fatalf("%v\n%s", err, stderr)
	}
	if len(stack.putKeys) != 0 || indexTags(stack)[frontmatterTag] == "" {
		t.Fatalf("uploaded %v, tags %v", stack.putKeys, indexTags(stack))
	}
	// A dry run with other patterns plans the files whose stored form changes.
	if err := runGv(a, stdout, stderr, "sync", dir, "acme/docs", "--frontmatter-glob", "other.*", "--dry-run"); err != nil {
		t.Fatalf("%v\n%s", err, stderr)
	}
	if got := stdout.String(); !strings.Contains(got, "+ guide.md") || strings.Contains(got, "other.md") || !strings.Contains(got, `~ tag sync.frontmatter={"generation":2,"globs":["other.*"]}`) {
		t.Fatalf("plan = %q", got)
	}
}

func TestSyncFrontmatterChangeDeletesOnlyWhatTheCommitsRemoved(t *testing.T) {
	dir, git := gitRepoForTest(t)
	writeFiles(t, dir, map[string]string{"guide.md": "---\ntitle: Guide\n---\nbody\n", "old.txt": "old\n"})
	git("add", ".")
	git("commit", "-q", "-m", "initial")
	stack := newSyncStack()
	a, stdout, stderr := startStack(t, stack)
	if err := runGv(a, stdout, stderr, "sync", dir, "acme/docs"); err != nil {
		t.Fatalf("%v\n%s", err, stderr)
	}
	// A document added some other way, which no file in the repository has.
	extra := filepath.Join(t.TempDir(), "extra.txt")
	if err := os.WriteFile(extra, []byte("extra\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runGv(a, stdout, stderr, "upload", extra, "--index", "acme/docs"); err != nil {
		t.Fatalf("%v\n%s", err, stderr)
	}
	git("rm", "-q", "old.txt")
	git("commit", "-q", "-m", "remove old")
	if err := runGv(a, stdout, stderr, "sync", dir, "acme/docs", "--frontmatter"); err != nil {
		t.Fatalf("%v\n%s", err, stderr)
	}
	if _, ok := stack.objects["extra.txt"]; !ok {
		t.Fatal("the frontmatter change deleted a document the commits did not remove")
	}
	if _, ok := stack.objects["old.txt"]; ok {
		t.Fatal("the file the commits removed was not deleted")
	}
	if !stack.frontmatter["guide.md"] {
		t.Fatal("guide.md was not stored with the new setting")
	}
}

func TestEncodeUploadsEndsABatchBeforeTheBodyLimit(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"a.md": "---\ntitle: A\n---\nbody\n",
		"b.md": "---\ntitle: B\n---\nbody\n",
		"c.md": "---\ntitle: C\n---\nbody\n",
	})
	config := &frontmatterConfig{globs: defaultFrontmatterGlobs}
	files := collectUploadFiles(t, root, "")
	for i := range files {
		files[i].frontmatter = config
	}
	jobs, _, err := makeUploadJobs(files, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 1 || len(jobs[0].files) != 3 {
		t.Fatalf("%d jobs", len(jobs))
	}
	// Room for one record and not two: each batch holds one document, and
	// the batches hold every document in order.
	limit := len(jobs[0].data) / 2
	previous := maxBatchBody
	maxBatchBody = limit
	t.Cleanup(func() { maxBatchBody = previous })
	jobs, _, err = makeUploadJobs(files, true)
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, job := range jobs {
		if len(job.files) != 1 || len(job.data) > limit || bytes.Count(job.data, []byte("\n")) != 1 {
			t.Fatalf("job of %d files, %d bytes", len(job.files), len(job.data))
		}
		var record uploadRecord
		if err := json.Unmarshal(job.data, &record); err != nil || record.Key != job.files[0].key || record.SearchFrom != "frontmatter" {
			t.Fatalf("record %+v (%v) in the job for %s", record, err, job.files[0].key)
		}
		keys = append(keys, record.Key)
	}
	if !slices.Equal(keys, []string{"a.md", "b.md", "c.md"}) {
		t.Fatalf("keys = %v", keys)
	}
}

func TestRemoteFromSummaryKeepsOtherFieldsOnlyToCompareThem(t *testing.T) {
	document := httpapi.DocumentSummary{
		Key: "a.md", ContentBytes: 5, Searchable: true,
		Metadata: taggedMetadata(httpapi.Metadata{
			"path":  httpapi.NewStringMetadataValue("a.md"),
			"title": httpapi.NewStringMetadataValue("A"),
		}),
	}
	if remote := remoteFromSummary(document, false); remote.described != nil {
		t.Fatalf("kept %v without comparing", remote.described)
	}
	if remote := remoteFromSummary(document, true); !mapsEqual(remote.described, map[string]string{"title": "string:A"}) {
		t.Fatalf("described = %v", remote.described)
	}
}

func TestSyncFrontmatterChangeKeepsTheFieldsOfOtherFiles(t *testing.T) {
	dir := plainDir(t)
	writeFiles(t, dir, map[string]string{"guide.md": "---\ntitle: Guide\n---\nbody\n", "notes.txt": "notes\n"})
	stack := newSyncStack()
	a, stdout, stderr := startStack(t, stack)
	if err := runGv(a, stdout, stderr, "sync", dir, "acme/docs"); err != nil {
		t.Fatalf("%v\n%s", err, stderr)
	}
	// A field set on notes.txt some other way.
	stack.mu.Lock()
	stack.metadata["notes.txt"]["owner"] = taggedMetadataValue(httpapi.NewStringMetadataValue("search"))
	stack.mu.Unlock()
	stack.putKeys = nil
	if err := runGv(a, stdout, stderr, "sync", dir, "acme/docs", "--frontmatter"); err != nil {
		t.Fatalf("%v\n%s", err, stderr)
	}
	if !slices.Equal(stack.putKeys, []string{"guide.md"}) {
		t.Fatalf("uploaded %v", stack.putKeys)
	}
	if _, ok := stack.metadata["notes.txt"]["owner"]; !ok {
		t.Fatal("the frontmatter change removed a field of a file it does not read")
	}
	// Turning it off again leaves notes.txt alone too.
	stack.putKeys = nil
	if err := runGv(a, stdout, stderr, "sync", dir, "acme/docs"); err != nil {
		t.Fatalf("%v\n%s", err, stderr)
	}
	if !slices.Equal(stack.putKeys, []string{"guide.md"}) {
		t.Fatalf("uploaded %v", stack.putKeys)
	}
}

func TestSyncFrontmatterRecoversAnInterruptedChangeOfAnotherCommit(t *testing.T) {
	dir, git := gitRepoForTest(t)
	writeFiles(t, dir, map[string]string{"notes.txt": "version one\n", "guide.md": "---\ntitle: Guide\n---\nbody\n"})
	git("add", ".")
	git("commit", "-q", "-m", "A")
	commitA := git("rev-parse", "HEAD")
	stack := newSyncStack()
	a, stdout, stderr := startStack(t, stack)
	if err := runGv(a, stdout, stderr, "sync", dir, "acme/docs"); err != nil {
		t.Fatalf("%v\n%s", err, stderr)
	}
	// Commit B changes notes.txt without changing its size or time.
	path := filepath.Join(dir, "notes.txt")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	keepTime := func() {
		t.Helper()
		if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
			t.Fatal(err)
		}
	}
	writeFiles(t, dir, map[string]string{"notes.txt": "version two\n"})
	keepTime()
	git("commit", "-q", "-am", "B")

	// The change to B stops after notes.txt is written and before the tags
	// move: the index still says A.
	stack.refuse = map[string]bool{"guide.md": true}
	if err := runGv(a, stdout, stderr, "sync", dir, "acme/docs", "--frontmatter"); err == nil {
		t.Fatal("the sync with a refused document succeeded")
	}
	if stack.objects["notes.txt"] != "version two\n" || indexTags(stack)[gitCommitTag] != commitA {
		t.Fatalf("notes.txt = %q, git.commit = %s", stack.objects["notes.txt"], indexTags(stack)[gitCommitTag])
	}

	// Back at A, with the same size and time, the next sync restores A's
	// notes.txt.
	stack.refuse = nil
	git("checkout", "-q", commitA)
	keepTime()
	if err := runGv(a, stdout, stderr, "sync", dir, "acme/docs", "--frontmatter"); err != nil {
		t.Fatalf("%v\n%s", err, stderr)
	}
	if stack.objects["notes.txt"] != "version one\n" {
		t.Fatalf("notes.txt = %q", stack.objects["notes.txt"])
	}
	if tag := parseFrontmatterState(indexTags(stack)[frontmatterTag], true); tag.Pending || tag.Commit != "" {
		t.Fatalf("tag = %+v", tag)
	}
}
