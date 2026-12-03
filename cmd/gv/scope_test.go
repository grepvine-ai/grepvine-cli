// Copyright 2026 Treeverse, Inc.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/grepvine-ai/grepvine-cli/internal/httpapi"
)

// --expires never sends a null expiry; without --expires, gv asks for 90 days.
func TestExpiresNever(t *testing.T) {
	request, err := (&scopeFlags{expires: "never"}).request("ci", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	body, err := request.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"expires_at":null`) {
		t.Fatalf("request = %s", body)
	}
	if got := describeKeyScope(&httpapi.DeviceToken{Permissions: []httpapi.Permission{"read"}}); got != "all organizations · all indexes · read · never expires" {
		t.Fatalf("describeKeyScope = %q", got)
	}
	now := time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC)
	request, err = (&scopeFlags{}).request("ci", now)
	if err != nil {
		t.Fatal(err)
	}
	if at, ok := request.ExpiresAt.Get(); !ok || !at.Equal(now.AddDate(0, 0, 90)) {
		t.Fatalf("default expiry = %v, want 90 days", request.ExpiresAt)
	}
	if got := fmt.Sprint(request.Permissions); got != "[search read write create_index manage_index]" {
		t.Fatalf("default permissions = %s, want search, read, write, create_index and manage_index", got)
	}
	// A list of indexes cannot carry create_index, so the default leaves it out.
	if request, err = (&scopeFlags{organization: "acme", indexes: []string{"docs"}}).request("ci", now); err != nil || fmt.Sprint(request.Permissions) != "[search read write manage_index]" {
		t.Fatalf("default permissions with --index = %v, %v", request, err)
	}
	if _, err := (&scopeFlags{organization: "acme", permissions: []string{"read_usage"}}).request("ci", now); err != nil {
		t.Fatalf("--permission read_usage: %v", err)
	}
}

// --agent needs --org, and a key acting as an agent says so.
func TestAgentScope(t *testing.T) {
	if _, err := (&scopeFlags{agent: "ci"}).request("ci", time.Now()); err == nil || !strings.Contains(err.Error(), "--agent needs --org") {
		t.Fatalf("--agent without --org: %v", err)
	}
	request, err := (&scopeFlags{organization: "acme", agent: "ci", expires: "never"}).request("ci", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if agent, _ := request.Agent.Get(); agent != "ci" {
		t.Fatalf("agent = %v", request.Agent)
	}
	key := &httpapi.DeviceToken{Organization: httpapi.NewOptName("acme"), Agent: httpapi.NewOptName("ci"), Permissions: []httpapi.Permission{"search"}}
	if got := describeKeyScope(key); got != "as agent ci of acme · all indexes · search · never expires" {
		t.Fatalf("describeKeyScope = %q", got)
	}
}

// --no-indexes sends an empty list, which reaches no index; no flag sends
// none, which reaches every index.
func TestNoIndexes(t *testing.T) {
	if _, err := (&scopeFlags{noIndexes: true}).request("ci", time.Now()); err == nil || !strings.Contains(err.Error(), "--no-indexes needs --org") {
		t.Fatalf("--no-indexes without --org: %v", err)
	}
	if _, err := (&scopeFlags{organization: "acme", noIndexes: true, indexes: []string{"docs"}}).request("ci", time.Now()); err == nil {
		t.Fatal("--no-indexes with --index: no error")
	}
	for _, c := range []struct {
		flags scopeFlags
		want  string
	}{
		{scopeFlags{organization: "acme", noIndexes: true}, `"indexes":[]`},
		{scopeFlags{organization: "acme"}, ""},
	} {
		request, err := c.flags.request("ci", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		body, err := request.MarshalJSON()
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(string(body), `"indexes"`); got != (c.want != "") || !strings.Contains(string(body), c.want) {
			t.Fatalf("request = %s, want %q", body, c.want)
		}
	}
	key := &httpapi.DeviceToken{Organization: httpapi.NewOptName("acme"), Indexes: httpapi.IndexScope{}, Permissions: []httpapi.Permission{"search"}}
	if got := describeKeyScope(key); got != "acme · no indexes · search · never expires" {
		t.Fatalf("describeKeyScope = %q", got)
	}
}
