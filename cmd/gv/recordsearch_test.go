// Copyright 2026 Treeverse, Inc.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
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
