// Copyright 2026 Treeverse, Inc.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/grepvine-ai/grepvine-cli/internal/httpapi"
)

func TestIndexRecordsSetting(t *testing.T) {
	stack := &fakeService{objects: map[string]string{}, revisions: map[string]string{}, indexes: map[string]*httpapi.Index{}}
	a, stdout, stderr := startStack(t, stack)
	for _, step := range []struct{ args, want string }{
		{"index create acme/plain", "Records:   off\n"},
		{"index create acme/logs --records auto", "Records:   auto\n"},
		{"index update acme/logs --records on", "Records:   on\n"},
		{"index update acme/logs --description logs", "Records:   on\n"},
		{"index info acme/logs", "Records:   on\n"},
	} {
		stdout.Reset()
		if err := runGv(a, stdout, stderr, strings.Fields(step.args)...); err != nil {
			t.Fatalf("gv %s: %v", step.args, err)
		}
		if !strings.Contains(stdout.String(), step.want) {
			t.Fatalf("gv %s output = %q, want %q", step.args, stdout.String(), step.want)
		}
	}
	if index := stack.indexes["logs"]; index.Description != "logs" {
		t.Fatalf("description = %q", index.Description)
	}
	for _, args := range []string{"index create acme/other --records yes", "index update acme/logs --records yes"} {
		if err := runGv(a, stdout, stderr, strings.Fields(args)...); err == nil || !strings.Contains(err.Error(), "auto, on or off") {
			t.Fatalf("gv %s error = %v", args, err)
		}
	}
}

func TestSearchRecords(t *testing.T) {
	var requests []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request map[string]any
		_ = json.NewDecoder(r.Body).Decode(&request)
		requests = append(requests, request)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"results":[{"key":"app.jsonl","revision":"r1","line_number":2,"last_line_number":2,"line_start_offset":0,"line_end_offset":14,"text_start_offset":0,"text_line_number":2,"text":"{\"status\":503}","matches":[],"text_truncated":false,"matches_truncated":false}],"pagination":{"next_page_id":"","has_next":false}}`)
	}))
	defer server.Close()
	a, stdout, stderr := testApp(t, server.URL+"/v1")
	if err := saveConfig(a.configPath, config{APIKey: "test-key"}); err != nil {
		t.Fatal(err)
	}

	// The pattern can be left out, with or without --index.
	for _, test := range []struct {
		args    []string
		pattern string
	}{
		{[]string{"acme/logs"}, ""},
		{[]string{"--index", "acme/logs"}, ""},
		{[]string{"acme/logs", "timeout"}, "timeout"},
		{[]string{"--index", "acme/logs", "timeout"}, "timeout"},
	} {
		requests = nil
		stdout.Reset()
		if err := runGv(a, stdout, stderr, append([]string{"search", "--record-filter", "status >= 500"}, test.args...)...); err != nil {
			t.Fatalf("%v: %v", test.args, err)
		}
		if want := "app.jsonl:2:{\"status\":503}\n"; stdout.String() != want {
			t.Fatalf("%v: output = %q, want %q", test.args, stdout.String(), want)
		}
		if first := requests[0]; first["pattern"] != test.pattern || first["record_filter"] != "status >= 500" {
			t.Fatalf("%v: request = %v", test.args, first)
		}
	}

	requests = nil
	if err := runGv(a, stdout, stderr, "search", "acme/logs", "-U", "--record-filter", "status >= 500"); err == nil || !strings.Contains(err.Error(), "-U") {
		t.Fatalf("multiline error = %v", err)
	}
	for _, args := range [][]string{{"search"}, {"search", "acme/logs"}, {"search", "--index", "acme/logs"}} {
		if err := runGv(a, stdout, stderr, args...); err == nil || !strings.Contains(err.Error(), "PATTERN") {
			t.Fatalf("gv %v error = %v", args, err)
		}
	}
	if len(requests) != 0 {
		t.Fatalf("a refused search sent %d requests", len(requests))
	}
}

func TestSearchSelectsFields(t *testing.T) {
	var requests []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request map[string]any
		_ = json.NewDecoder(r.Body).Decode(&request)
		requests = append(requests, request)
		w.Header().Set("Content-Type", "application/json")
		result := func(line, last int, selected, after string) string {
			return fmt.Sprintf(`{"key":"app.jsonl","revision":"r1","line_number":%d,"last_line_number":%d,"line_start_offset":0,"line_end_offset":14,"text_start_offset":0,"text_line_number":%d,"text":"","matches":[{"offset":3,"length":2}],"text_truncated":false,"matches_truncated":false,"selected":%s%s}`, line, last, line, selected, after)
		}
		fmt.Fprintf(w, `{"results":[%s,%s,%s],"pagination":{"next_page_id":"","has_next":false}}`,
			result(2, 2, `{"record":{"http.status":503,"a\"b":[1, null],"id":9007199254740993},"record_truncated":false}`, ""),
			result(4, 5, `{"record":{},"record_truncated":false}`, `,"lines_after":[{"line_number":6,"text":"next","text_truncated":false}]`),
			result(9, 9, `{"record":{"id":1},"record_truncated":true}`, ""))
	}))
	defer server.Close()
	a, stdout, stderr := testApp(t, server.URL+"/v1")
	if err := saveConfig(a.configPath, config{APIKey: "test-key"}); err != nil {
		t.Fatal(err)
	}

	// Fields print in the order asked for, as the line writes them; a line
	// without any prints an empty object, once however many lines it covers.
	if err := runGv(a, stdout, stderr, "search", "acme/logs", "timeout", "--color=always", "--select", "id,http.status", "--select", `"a""b"`, "--select", "missing"); err != nil {
		t.Fatal(err)
	}
	plain := strings.NewReplacer(ansiPath, "", ansiLine, "", ansiReset, "").Replace(stdout.String())
	if want := "app.jsonl:2:{\"id\":9007199254740993,\"http.status\":503,\"a\\\"b\":[1, null]}\napp.jsonl:4:{}\napp.jsonl-6-next\napp.jsonl:9:{\"id\":1}\n"; plain != want {
		t.Fatalf("output = %q, want %q", plain, want)
	}
	if !strings.Contains(stderr.String(), "too large to return: 1") {
		t.Fatalf("stderr = %q, want a note about the fields left out", stderr.String())
	}
	if got, want := fmt.Sprint(requests[0]["select"]), `map[record:[id http.status a"b missing] text:false]`; got != want {
		t.Fatalf("select = %s, want %s", got, want)
	}

	stdout.Reset()
	if err := runGv(a, stdout, stderr, "search", "acme/logs", "timeout", "--json", "--select", "id", "--select-text"); err != nil {
		t.Fatal(err)
	}
	if got, want := fmt.Sprint(requests[1]["select"]), `map[record:[id] text:true]`; got != want {
		t.Fatalf("select = %s, want %s", got, want)
	}
	if !strings.Contains(stdout.String(), `"id":9007199254740993`) || !strings.Contains(stdout.String(), `"record_truncated":true`) {
		t.Fatalf("JSON output = %s", stdout.String())
	}

	requests = nil
	for _, test := range []struct{ args, want string }{
		{"--select=", "at least one field"},
		{"--select-text --json", "requires --select"},
		{"--select id --select-text", "--json"},
	} {
		if err := runGv(a, stdout, stderr, append([]string{"search", "acme/logs", "timeout"}, strings.Fields(test.args)...)...); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("gv search %s error = %v, want %q", test.args, err, test.want)
		}
	}
	// A search without --select asks for none, so its output stays the same.
	if err := runGv(a, stdout, stderr, "search", "acme/logs", "timeout"); err != nil {
		t.Fatal(err)
	}
	if len(requests) != 1 || requests[0]["select"] != nil {
		t.Fatalf("requests = %v, want one without select", requests)
	}
}
