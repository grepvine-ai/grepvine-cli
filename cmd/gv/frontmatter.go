// Copyright 2026 Treeverse, Inc.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/spf13/cobra"
	"go.yaml.in/yaml/v3"

	"github.com/grepvine-ai/grepvine-cli/internal/httpapi"
)

const (
	// maxFrontmatterBytes bounds how far into a document a frontmatter block
	// may reach: its closing line, with that line's line feed, must end
	// within it. The service applies the same limit.
	maxFrontmatterBytes = 64 << 10
	// The limits the API puts on a document's metadata.
	maxMetadataFields     = 64
	maxMetadataBytes      = 64 << 10
	maxMetadataNameBytes  = 256
	maxMetadataTextLength = 8192
	// frontmatterTag records on an index the --frontmatter-glob patterns of
	// the last sync, so the next one knows when they changed.
	frontmatterTag = "sync.frontmatter"
)

// defaultFrontmatterGlobs are the Markdown-like files --frontmatter reads.
var defaultFrontmatterGlobs = []string{"*.md", "*.mdx", "*.markdown", "*.qmd", "*.Rmd"}

// fileMetadataFields are the fields every uploaded file carries. They win
// over frontmatter fields of the same name.
var fileMetadataFields = []string{"path", "size", "mtime"}

// frontmatterConfig is the --frontmatter setting of one upload or sync.
type frontmatterConfig struct {
	globs []string
	// listWarned makes the warning about skipped lists appear once per
	// command rather than once per file.
	listWarned atomic.Bool
}

// newFrontmatterConfig returns the setting the flags ask for, or nil when
// frontmatter is off. --frontmatter-glob implies --frontmatter.
func newFrontmatterConfig(enabled bool, globs []string) (*frontmatterConfig, error) {
	if !enabled && len(globs) == 0 {
		return nil, nil
	}
	if len(globs) == 0 {
		globs = defaultFrontmatterGlobs
	}
	config := &frontmatterConfig{}
	for _, glob := range globs {
		glob = strings.TrimSpace(glob)
		if glob == "" {
			continue
		}
		if _, err := path.Match(glob, ""); err != nil {
			return nil, fmt.Errorf("--frontmatter-glob %q is not a valid pattern", glob)
		}
		if !slices.Contains(config.globs, glob) {
			config.globs = append(config.globs, glob)
		}
	}
	if len(config.globs) == 0 {
		return nil, errors.New("--frontmatter-glob needs at least one pattern, for example *.md")
	}
	// Leave room in the 1,024-character tag for any generation number.
	if len(frontmatterState{Generation: math.MaxInt64, Globs: config.sortedGlobs()}.tagValue()) > 1024 {
		return nil, errors.New("--frontmatter-glob patterns must total under 1,000 characters")
	}
	return config, nil
}

// sortedGlobs is the setting as the index records it: the patterns, sorted,
// and none when frontmatter is off.
func (c *frontmatterConfig) sortedGlobs() []string {
	if c == nil {
		return []string{}
	}
	sorted := slices.Clone(c.globs)
	slices.Sort(sorted)
	return sorted
}

// frontmatterState is the sync.frontmatter tag: the patterns of the last
// sync, and how many times the setting changed. The count makes each change
// a request of its own, even one back to an earlier setting. Pending marks a
// change a sync began and did not finish, so some documents may be stored
// the new way and some the old.
type frontmatterState struct {
	Generation int64    `json:"generation"`
	Globs      []string `json:"globs"`
	Pending    bool     `json:"pending,omitempty"`
	// From holds, while a change is pending, the patterns of every earlier
	// setting some documents may still be stored with.
	From []string `json:"from,omitempty"`
	// Commit is, while a change in a git work tree is pending, the commit
	// that sync was writing, which some documents may hold.
	Commit string `json:"commit,omitempty"`
	// unknown marks a tag gv cannot read, which counts as a change.
	unknown bool
}

// parseFrontmatterState reads the tag; an index without it never had
// --frontmatter.
func parseFrontmatterState(value string, present bool) frontmatterState {
	state := frontmatterState{Globs: []string{}}
	if !present {
		return state
	}
	if err := json.Unmarshal([]byte(value), &state); err != nil || state.Generation < 0 || state.Globs == nil {
		return frontmatterState{Globs: []string{}, unknown: true}
	}
	return state
}

func (s frontmatterState) tagValue() string {
	encoded, _ := json.Marshal(s)
	return string(encoded)
}

// changedTo reports whether a sync with this setting has to look again at
// what each document holds: the setting differs from the last sync's, or a
// change was left unfinished, whichever setting this sync asks for.
func (s frontmatterState) changedTo(c *frontmatterConfig) bool {
	return s.unknown || s.Pending || !slices.Equal(s.Globs, c.sortedGlobs())
}

// begin is the tag a sync records before it changes any document for this
// setting; commit is the commit it writes, or empty outside git. Finishing an
// unfinished change to the same setting keeps its generation, so the resumed
// requests are the same; any other change takes a new one.
func (s frontmatterState) begin(c *frontmatterConfig, commit string) frontmatterState {
	globs := c.sortedGlobs()
	generation := s.Generation + 1
	if s.Pending && !s.unknown && slices.Equal(s.Globs, globs) {
		generation = s.Generation
	}
	// The documents may be stored with any setting not yet finished, or the
	// last finished one. A tag gv cannot read could be any setting: * names
	// every file.
	var from []string
	switch {
	case s.unknown:
		from = []string{"*"}
	case s.Pending:
		from = append(slices.Clone(s.From), s.Globs...)
	default:
		from = slices.Clone(s.Globs)
	}
	slices.Sort(from)
	from = slices.Compact(from)
	begun := frontmatterState{Generation: generation, Globs: globs, Pending: true, From: from, Commit: commit}
	if len(begun.tagValue()) > 1024 {
		// Too many unfinished settings to list: compare every file.
		begun.From = []string{"*"}
	}
	return begun
}

// finished is the tag a sync records once every document matches.
func (s frontmatterState) finished() frontmatterState {
	return frontmatterState{Generation: s.Generation, Globs: s.Globs}
}

// requestSalt sets the uploads of one change apart from those of any other.
// It names the change by its generation and setting alone, so a sync that
// finishes the change presents the keys the interrupted one did.
func (s frontmatterState) requestSalt() string {
	globs, _ := json.Marshal(s.Globs)
	return fmt.Sprintf("sync.frontmatter\x00%d\x00%s", s.Generation, globs)
}

// mayHold reports whether the document under key may hold frontmatter fields
// or a later search start from an earlier setting.
func (s frontmatterState) mayHold(key string) bool {
	return s.unknown || matchGlobs(s.Globs, key) || matchGlobs(s.From, key)
}

// matches reports whether a key names a file whose frontmatter is read. A
// pattern without a slash matches the file name, one with a slash the whole
// key; both ignore case, so README.MD is Markdown too.
func (c *frontmatterConfig) matches(key string) bool {
	if c == nil {
		return false
	}
	return matchGlobs(c.globs, key)
}

// matchGlobs reports whether any of the patterns matches key, as matches
// describes.
func matchGlobs(globs []string, key string) bool {
	lowerKey := strings.ToLower(key)
	lowerName := strings.ToLower(path.Base(key))
	for _, glob := range globs {
		target := lowerName
		if strings.Contains(glob, "/") {
			target = lowerKey
		}
		if ok, _ := path.Match(strings.ToLower(glob), target); ok {
			return true
		}
	}
	return false
}

// ---- detection --------------------------------------------------------------

var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

// frontmatterBlock finds a leading frontmatter block, by the rules the
// service applies to search_from: frontmatter. The first line is "---" (after
// an optional byte order mark); a later line is "---" or "..."; either may
// end in spaces, tabs or a carriage return. The closing line and its line
// feed end within the first 64 KiB, and at least one line follows it.
//
// It returns the text between the two fence lines and the 1-based number of
// the first line after the block, which is where a search starts.
func frontmatterBlock(content []byte) (block []byte, firstLine int, ok bool) {
	window := content[:min(len(content), maxFrontmatterBytes)]
	position := 0
	if bytes.HasPrefix(window, utf8BOM) {
		position = len(utf8BOM)
	}
	first, next, terminated := nextLine(window, position)
	if !terminated || !isFence(first, "---") {
		return nil, 0, false
	}
	start := next
	number := 1
	for position = next; position < len(window); {
		current, after, terminated := nextLine(window, position)
		number++
		if !terminated {
			return nil, 0, false
		}
		if isFence(current, "---") || isFence(current, "...") {
			if after >= len(content) {
				// Only frontmatter: the document keeps every line.
				return nil, 0, false
			}
			return content[start:position], number + 1, true
		}
		position = after
	}
	return nil, 0, false
}

// nextLine returns the line starting at position without its line feed, the
// offset after its line feed, and whether a line feed ends it.
func nextLine(content []byte, position int) ([]byte, int, bool) {
	relative := bytes.IndexByte(content[position:], '\n')
	if relative < 0 {
		return content[position:], len(content), false
	}
	return content[position : position+relative], position + relative + 1, true
}

// isFence reports whether line is fence followed only by spaces, tabs or a
// carriage return.
func isFence(line []byte, fence string) bool {
	if !bytes.HasPrefix(line, []byte(fence)) {
		return false
	}
	for _, b := range line[len(fence):] {
		if b != ' ' && b != '\t' && b != '\r' {
			return false
		}
	}
	return true
}

// readFrontmatterHead reads as much of a document as detection looks at:
// the first 64 KiB and one byte more, which tells whether a line follows a
// block that ends exactly at the limit.
func readFrontmatterHead(reader io.Reader) ([]byte, error) {
	head, err := io.ReadAll(io.LimitReader(reader, maxFrontmatterBytes+1))
	if err != nil {
		return nil, err
	}
	return head, nil
}

// ---- mapping ----------------------------------------------------------------

// frontmatterField is one metadata field read from a frontmatter block.
type frontmatterField struct {
	name  string
	value httpapi.MetadataValue
}

// frontmatterResult is what an upload sends for one file whose frontmatter is
// read.
type frontmatterResult struct {
	// fields are the metadata fields from the block, in the order the
	// metadata limit keeps them.
	fields []frontmatterField
	// firstLine is the first line a search matches: after the block, or 1
	// when the file has none.
	firstLine int
}

// maxFrontmatterNodes bounds the work of mapping one block. Aliases let a
// small block name the same values many times over; a block that needs more
// than this is stored without its fields.
const maxFrontmatterNodes = 100_000

// extractFrontmatter reads the frontmatter of one file. base is the file's own
// metadata, which the fields have to fit beside. warn receives what was left
// out and why, already naming the file.
func (c *frontmatterConfig) extractFrontmatter(name string, head []byte, base httpapi.Metadata, warn func(string)) frontmatterResult {
	block, firstLine, ok := frontmatterBlock(head)
	if !ok {
		return frontmatterResult{firstLine: 1}
	}
	result := frontmatterResult{firstLine: firstLine}
	var root yaml.Node
	if err := yaml.Unmarshal(block, &root); err != nil {
		warn(fmt.Sprintf("%s: the frontmatter is not valid YAML, so only the file's own metadata is stored: %s", name, yamlErrorText(err)))
		return result
	}
	if root.Kind == 0 || len(root.Content) == 0 {
		return result // An empty block.
	}
	mapping := resolveAlias(root.Content[0])
	if mapping == nil || (mapping.Kind == yaml.ScalarNode && mapping.ShortTag() == "!!null") {
		return result
	}
	if mapping.Kind != yaml.MappingNode {
		warn(fmt.Sprintf("%s: the frontmatter is not a YAML mapping of names to values, so only the file's own metadata is stored", name))
		return result
	}
	mapper := frontmatterMapper{seen: map[string]bool{}, active: map[*yaml.Node]bool{}, nesting: map[*yaml.Node]bool{}, budget: maxFrontmatterNodes}
	mapper.mapping(mapping, "")
	if mapper.exhausted {
		warn(fmt.Sprintf("%s: the frontmatter repeats its values through aliases too many times, so only the file's own metadata is stored", name))
		return result
	}
	if mapper.skippedList && c != nil && c.listWarned.CompareAndSwap(false, true) {
		warn("frontmatter lists of plain values, such as tags, are not stored as metadata yet; lists of entries are stored as their count")
	}
	for _, field := range mapper.reserved {
		warn(fmt.Sprintf("%s: frontmatter field %s is ignored; the file's own %s is stored", name, field, field))
	}
	if mapper.cyclic {
		mapper.invalid = append(mapper.invalid, "a mapping that merges or refers to itself")
	}
	if len(mapper.invalid) > 0 {
		warn(fmt.Sprintf("%s: frontmatter fields not stored: %s", name, strings.Join(mapper.invalid, "; ")))
	}
	fields, dropped := limitFrontmatterFields(mapper.fields, base)
	if len(dropped) > 0 {
		warn(fmt.Sprintf("%s: a document holds at most %d metadata fields or %d KiB of them; not stored: %s", name, maxMetadataFields, maxMetadataBytes>>10, strings.Join(dropped, ", ")))
	}
	result.fields = fields
	return result
}

func yamlErrorText(err error) string {
	return strings.TrimPrefix(err.Error(), "yaml: ")
}

// resolveAlias follows an alias to the value it names. YAML puts no anchor
// on an alias, so the chain is short; the bound guards a malformed tree.
func resolveAlias(node *yaml.Node) *yaml.Node {
	for range 64 {
		if node == nil || node.Kind != yaml.AliasNode {
			return node
		}
		node = node.Alias
	}
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null"}
}

// frontmatterMapper flattens a YAML mapping into metadata fields.
type frontmatterMapper struct {
	fields      []frontmatterField
	seen        map[string]bool
	invalid     []string
	reserved    []string
	skippedList bool
	// active holds the mappings whose merges are being expanded, and
	// nesting the mappings whose values are being mapped, on the current
	// path, so a mapping that merges or holds itself stops instead of
	// recursing.
	active  map[*yaml.Node]bool
	nesting map[*yaml.Node]bool
	cyclic  bool
	// budget is how many more nodes the mapping may visit.
	budget    int
	exhausted bool
}

// spend takes one node from the budget, and reports false once it is gone.
func (m *frontmatterMapper) spend() bool {
	if m.budget <= 0 {
		m.exhausted = true
		return false
	}
	m.budget--
	return true
}

func (m *frontmatterMapper) add(name string, value httpapi.MetadataValue) {
	if slices.Contains(fileMetadataFields, name) {
		m.reserved = append(m.reserved, name)
		return
	}
	if m.seen[name] {
		m.invalid = append(m.invalid, name+" (appears twice)")
		return
	}
	m.seen[name] = true
	m.fields = append(m.fields, frontmatterField{name: name, value: value})
}

// yamlEntry is one name and value of a mapping.
type yamlEntry struct{ key, value *yaml.Node }

// entries returns a mapping's names and values with its << merge keys
// applied, as YAML defines them: a name the mapping states itself wins over a
// merged one wherever the << appears, and of several merged mappings the
// first that has a name wins. Merged entries take the place of the << key.
func (m *frontmatterMapper) entries(node *yaml.Node) []yamlEntry {
	if !m.spend() {
		return nil
	}
	if m.active[node] {
		m.cyclic = true
		return nil
	}
	m.active[node] = true
	defer delete(m.active, node)
	explicit := map[string]bool{}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if key := resolveAlias(node.Content[i]); key.Kind == yaml.ScalarNode && key.ShortTag() != "!!merge" {
			explicit[key.Value] = true
		}
	}
	var entries []yamlEntry
	merged := map[string]bool{}
	for i := 0; i+1 < len(node.Content); i += 2 {
		key, value := resolveAlias(node.Content[i]), resolveAlias(node.Content[i+1])
		if key.Kind != yaml.ScalarNode || key.ShortTag() != "!!merge" {
			entries = append(entries, yamlEntry{key, value})
			continue
		}
		var sources []*yaml.Node
		switch value.Kind {
		case yaml.MappingNode:
			sources = []*yaml.Node{value}
		case yaml.SequenceNode:
			for _, item := range value.Content {
				if item = resolveAlias(item); item.Kind == yaml.MappingNode {
					sources = append(sources, item)
				} else {
					m.invalid = append(m.invalid, "a << merge of something other than a mapping")
				}
			}
		default:
			m.invalid = append(m.invalid, "a << merge of something other than a mapping")
		}
		for _, source := range sources {
			for _, entry := range m.entries(source) {
				if entry.key.Kind == yaml.ScalarNode {
					if explicit[entry.key.Value] || merged[entry.key.Value] {
						continue
					}
					merged[entry.key.Value] = true
				}
				entries = append(entries, entry)
			}
		}
	}
	return entries
}

func (m *frontmatterMapper) mapping(node *yaml.Node, prefix string) {
	// A mapping that holds itself, through an alias, would nest forever.
	if m.nesting[node] {
		m.cyclic = true
		return
	}
	m.nesting[node] = true
	defer delete(m.nesting, node)
	for _, entry := range m.entries(node) {
		if m.exhausted {
			return
		}
		if entry.key.Kind != yaml.ScalarNode {
			m.invalid = append(m.invalid, "a name that is not text")
			continue
		}
		m.value(prefix+entry.key.Value, entry.value)
	}
}

func (m *frontmatterMapper) value(name string, node *yaml.Node) {
	if !m.spend() {
		return
	}
	switch node.Kind {
	case yaml.MappingNode:
		if !validMetadataName(name) {
			m.invalid = append(m.invalid, invalidNameReason(name))
			return
		}
		m.mapping(node, name+".")
	case yaml.SequenceNode:
		m.sequence(name, node)
	case yaml.ScalarNode:
		if !validMetadataName(name) {
			m.invalid = append(m.invalid, invalidNameReason(name))
			return
		}
		value, ok, reason := scalarMetadataValue(name, node)
		if reason != "" {
			m.invalid = append(m.invalid, name+" ("+reason+")")
			return
		}
		if ok {
			m.add(name, value)
		}
	}
}

// sequence stores a list of entries as its length, and, for verified, the
// latest time one of them was made. A list of plain values has no metadata
// type yet and is left out.
func (m *frontmatterMapper) sequence(name string, node *yaml.Node) {
	if len(node.Content) == 0 {
		return
	}
	for _, item := range node.Content {
		if resolveAlias(item).Kind != yaml.MappingNode {
			m.skippedList = true
			return
		}
	}
	count := name + ".count"
	if !validMetadataName(count) {
		m.invalid = append(m.invalid, invalidNameReason(name))
		return
	}
	m.add(count, httpapi.NewInt64MetadataValue(int64(len(node.Content))))
	if name != "verified" {
		return
	}
	var latest time.Time
	for _, item := range node.Content {
		for _, entry := range m.entries(resolveAlias(item)) {
			if entry.key.Kind != yaml.ScalarNode || entry.key.Value != "at" {
				continue
			}
			if stamp, ok := yamlTimestamp(entry.value, true); ok && stamp.After(latest) {
				latest = stamp
			}
		}
	}
	if !latest.IsZero() {
		m.add(name+".last_at", timestampMetadataValue(latest))
	}
}

// scalarMetadataValue converts one YAML value. It reports false for a null,
// which is left out, and a reason when the value cannot be stored.
func scalarMetadataValue(name string, node *yaml.Node) (httpapi.MetadataValue, bool, string) {
	switch node.ShortTag() {
	case "!!null":
		return httpapi.MetadataValue{}, false, ""
	case "!!bool":
		var flag bool
		if err := node.Decode(&flag); err != nil {
			return httpapi.MetadataValue{}, false, "not a valid boolean"
		}
		return httpapi.NewBoolMetadataValue(flag), true, ""
	case "!!int":
		var number int64
		if err := node.Decode(&number); err == nil {
			return httpapi.NewInt64MetadataValue(number), true, ""
		}
		var fraction float64
		if err := node.Decode(&fraction); err != nil {
			return httpapi.MetadataValue{}, false, "not a valid number"
		}
		return numberMetadataValue(fraction)
	case "!!float":
		var fraction float64
		if err := node.Decode(&fraction); err != nil {
			return httpapi.MetadataValue{}, false, "not a valid number"
		}
		return numberMetadataValue(fraction)
	case "!!timestamp":
		if stamp, ok := yamlTimestamp(node, false); ok {
			return timestampMetadataValue(stamp), true, ""
		}
		return httpapi.MetadataValue{}, false, "not a valid timestamp"
	}
	if isTimestampField(name) {
		if stamp, ok := yamlTimestamp(node, true); ok {
			return timestampMetadataValue(stamp), true, ""
		}
	}
	if len([]rune(node.Value)) > maxMetadataTextLength {
		return httpapi.MetadataValue{}, false, fmt.Sprintf("longer than %d characters", maxMetadataTextLength)
	}
	return httpapi.NewStringMetadataValue(node.Value), true, ""
}

func numberMetadataValue(number float64) (httpapi.MetadataValue, bool, string) {
	if math.IsNaN(number) || math.IsInf(number, 0) {
		return httpapi.MetadataValue{}, false, "not a finite number"
	}
	return httpapi.NewTaggedMetadataValueMetadataValue(httpapi.NewTaggedNumberMetadataValueTaggedMetadataValue(
		httpapi.TaggedNumberMetadataValue{Type: "number", Value: number})), true, ""
}

// isTimestampField reports whether a field holds a time even when the YAML
// spells it as a quoted string.
func isTimestampField(name string) bool {
	return name == "stale_after" || strings.HasSuffix(name, ".at")
}

// timestampLayouts are the spellings a date string may take. A date alone is
// midnight UTC, and a time without a zone is UTC.
var timestampLayouts = []string{
	time.RFC3339Nano,
	"2006-01-02T15:04:05.999999999",
	"2006-01-02 15:04:05.999999999Z07:00",
	"2006-01-02 15:04:05.999999999",
	"2006-01-02",
}

// yamlTimestamp reads a YAML timestamp, and also a date string when
// fromString is set.
func yamlTimestamp(node *yaml.Node, fromString bool) (time.Time, bool) {
	if node.Kind != yaml.ScalarNode {
		return time.Time{}, false
	}
	switch node.ShortTag() {
	case "!!timestamp":
		var stamp time.Time
		if err := node.Decode(&stamp); err == nil {
			return stamp.UTC(), true
		}
	case "!!str":
		if !fromString {
			return time.Time{}, false
		}
	default:
		return time.Time{}, false
	}
	text := strings.TrimSpace(node.Value)
	for _, layout := range timestampLayouts {
		if stamp, err := time.Parse(layout, text); err == nil {
			return stamp.UTC(), true
		}
	}
	return time.Time{}, false
}

func validMetadataName(name string) bool {
	if name == "" || len(name) > maxMetadataNameBytes {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		letter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		if i == 0 && !letter {
			return false
		}
		if !letter && (c < '0' || c > '9') && c != '_' && c != '.' && c != '-' {
			return false
		}
	}
	return true
}

func invalidNameReason(name string) string {
	shown := name
	if len(shown) > 60 {
		shown = shown[:57] + "..."
	}
	return fmt.Sprintf("%q (a field name starts with a letter and has at most %d letters, digits, _, . or -)", shown, maxMetadataNameBytes)
}

// frontmatterPriority orders fields for the metadata limit: the fields that
// describe a document's kind and freshness first, then the rest as the file
// lists them.
func frontmatterPriority(name string) int {
	switch name {
	case "type":
		return 0
	case "title":
		return 1
	case "description":
		return 2
	case "resource":
		return 3
	case "status":
		return 4
	case "stale_after":
		return 5
	}
	switch {
	case strings.HasPrefix(name, "generated."):
		return 6
	case strings.HasSuffix(name, ".count") || name == "verified.last_at":
		return 7
	}
	return 8
}

// limitFrontmatterFields keeps what fits beside the file's own fields in a
// document's metadata, and returns the names of the fields it left out. The
// size is counted on the tagged JSON form, which is never smaller than the
// form the API's 64 KiB limit counts, so what is kept is never refused.
func limitFrontmatterFields(fields []frontmatterField, base httpapi.Metadata) ([]frontmatterField, []string) {
	ordered := slices.Clone(fields)
	slices.SortStableFunc(ordered, func(a, b frontmatterField) int {
		return frontmatterPriority(a.name) - frontmatterPriority(b.name)
	})
	// An object is its braces, its members and a comma between each two.
	size := 2
	for name, value := range base {
		size += taggedMemberSize(name, value) + 1
	}
	count := len(base)
	var kept []frontmatterField
	var dropped []string
	for _, field := range ordered {
		member := taggedMemberSize(field.name, field.value)
		if count >= maxMetadataFields || member < 0 || size+member+1 > maxMetadataBytes {
			dropped = append(dropped, field.name)
			continue
		}
		size += member + 1
		count++
		kept = append(kept, field)
	}
	return kept, dropped
}

// taggedMemberSize is the length of "name":value in JSON, with the value in
// its tagged form, or -1 when it cannot be encoded.
func taggedMemberSize(name string, value httpapi.MetadataValue) int {
	encodedName, err := json.Marshal(name)
	if err != nil {
		return -1
	}
	encodedValue, err := json.Marshal(taggedMetadataValue(value))
	if err != nil {
		return -1
	}
	return len(encodedName) + 1 + len(encodedValue)
}

// mergeFrontmatter adds the fields from a frontmatter block to a file's own
// metadata. The file's fields were already kept out of fields.
func mergeFrontmatter(metadata httpapi.Metadata, fields []frontmatterField) httpapi.Metadata {
	for _, field := range fields {
		if _, exists := metadata[field.name]; !exists {
			metadata[field.name] = field.value
		}
	}
	return metadata
}

// frontmatterHelp is the part of the upload and sync help that describes
// what --frontmatter stores.
const frontmatterHelp = `
A frontmatter block is a first line of ---, a closing line of --- or ...,
ending within the first 64 KiB, and at least one line after it; a file
without one is searched whole. Only files the patterns match are read this
way, since other files, such as multi-document YAML, may begin with --- too.
Strings, integers and booleans are stored as they are, other numbers as
numbers, and dates as timestamps (a date alone is midnight UTC; a date string
in stale_after or a field ending in .at counts too). Nested fields are named
with dots (owner.team), nulls are left out, a list of entries is stored as
its count (sources.count; verified also stores verified.last_at), and lists
of plain values such as tags are not stored yet. path, size and mtime always
describe the file. A block that is not valid YAML leaves the file with only
those three, and a warning.`

// addFrontmatterFlags adds --frontmatter and --frontmatter-glob to upload or
// sync.
func addFrontmatterFlags(command *cobra.Command, enabled *bool, globs *[]string) {
	command.Flags().BoolVar(enabled, "frontmatter", false, "search Markdown files from after their frontmatter, and store its fields as metadata")
	command.Flags().StringSliceVar(globs, "frontmatter-glob", nil, "file name patterns --frontmatter reads (default *.md,*.mdx,*.markdown,*.qmd,*.Rmd); implies --frontmatter")
}

// ---- comparison -------------------------------------------------------------

// describedDiffers reports whether an upload with this setting would store a
// file differently from the document under its key: other frontmatter
// fields, or another first line to search. A nil setting expects neither.
// Only a file this setting or an earlier one reads is compared: the fields
// of any other file were set some other way, and are not gv's to change.
func (c *frontmatterConfig) describedDiffers(file uploadFile, info os.FileInfo, remote remoteDocument, earlier frontmatterState) (bool, error) {
	if !c.matches(file.key) && !earlier.mayHold(file.key) {
		return false, nil
	}
	expected := map[string]string{}
	firstLine := 1
	if c.matches(file.key) {
		handle, err := os.Open(file.localPath)
		if err != nil {
			return false, fmt.Errorf("read %s: %w", file.localPath, err)
		}
		head, err := readFrontmatterHead(handle)
		_ = handle.Close()
		if err != nil {
			return false, fmt.Errorf("read %s: %w", file.localPath, err)
		}
		// The upload reports what it leaves out; the comparison stays quiet.
		var quiet *frontmatterConfig
		file.size, file.mtime = info.Size(), info.ModTime()
		result := quiet.extractFrontmatter(file.key, head, fileMetadata(file), func(string) {})
		firstLine = result.firstLine
		for _, field := range result.fields {
			expected[field.name] = comparableMetadata(taggedMetadataValue(field.value))
		}
	}
	// A document that is not searchable reports no first line.
	if remote.searchable && remote.searchFromLine != firstLine {
		return true, nil
	}
	return !maps.Equal(expected, remote.described), nil
}

// taggedMetadataValue is a metadata value as a response reports it.
func taggedMetadataValue(value httpapi.MetadataValue) httpapi.TaggedMetadataValue {
	if text, ok := value.GetString(); ok {
		return httpapi.NewTaggedStringMetadataValueTaggedMetadataValue(httpapi.TaggedStringMetadataValue{Type: "string", Value: text})
	}
	if number, ok := value.GetInt64(); ok {
		return httpapi.NewTaggedIntegerMetadataValueTaggedMetadataValue(httpapi.TaggedIntegerMetadataValue{Type: "integer", Value: number})
	}
	if flag, ok := value.GetBool(); ok {
		return httpapi.NewTaggedBooleanMetadataValueTaggedMetadataValue(httpapi.TaggedBooleanMetadataValue{Type: "boolean", Value: flag})
	}
	return value.TaggedMetadataValue
}

// comparableMetadata spells a value with its type, timestamps to the second
// as a listing reports them.
func comparableMetadata(value httpapi.TaggedMetadataValue) string {
	if v, ok := value.GetTaggedStringMetadataValue(); ok {
		return "string:" + v.Value
	}
	if v, ok := value.GetTaggedIntegerMetadataValue(); ok {
		return "integer:" + strconv.FormatInt(v.Value, 10)
	}
	if v, ok := value.GetTaggedNumberMetadataValue(); ok {
		return "number:" + strconv.FormatFloat(v.Value, 'g', -1, 64)
	}
	if v, ok := value.GetTaggedBooleanMetadataValue(); ok {
		return "boolean:" + strconv.FormatBool(v.Value)
	}
	if v, ok := value.GetTaggedTimestampMetadataValue(); ok {
		return "timestamp:" + v.Value.UTC().Truncate(time.Second).Format(time.RFC3339)
	}
	return "unknown"
}
