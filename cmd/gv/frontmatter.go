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
	if len(config.tagValue()) > 1024 {
		return nil, errors.New("--frontmatter-glob patterns must total at most 1,024 characters")
	}
	return config, nil
}

// tagValue is how the index records the setting: the patterns, sorted.
func (c *frontmatterConfig) tagValue() string {
	if c == nil {
		return ""
	}
	sorted := slices.Clone(c.globs)
	slices.Sort(sorted)
	return strings.Join(sorted, ",")
}

// matches reports whether a key names a file whose frontmatter is read. A
// pattern without a slash matches the file name, one with a slash the whole
// key; both ignore case, so README.MD is Markdown too.
func (c *frontmatterConfig) matches(key string) bool {
	if c == nil {
		return false
	}
	lowerKey := strings.ToLower(key)
	lowerName := strings.ToLower(path.Base(key))
	for _, glob := range c.globs {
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

// extractFrontmatter reads the frontmatter of one file. warn receives what
// was left out and why, already naming the file.
func (c *frontmatterConfig) extractFrontmatter(name string, head []byte, warn func(string)) frontmatterResult {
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
	if mapping.Kind == yaml.ScalarNode && mapping.ShortTag() == "!!null" {
		return result
	}
	if mapping.Kind != yaml.MappingNode {
		warn(fmt.Sprintf("%s: the frontmatter is not a YAML mapping of names to values, so only the file's own metadata is stored", name))
		return result
	}
	mapper := frontmatterMapper{seen: map[string]bool{}}
	mapper.mapping(mapping, "")
	if mapper.skippedList && c != nil && c.listWarned.CompareAndSwap(false, true) {
		warn("frontmatter lists of plain values, such as tags, are not stored as metadata yet; lists of entries are stored as their count")
	}
	for _, field := range mapper.reserved {
		warn(fmt.Sprintf("%s: frontmatter field %s is ignored; the file's own %s is stored", name, field, field))
	}
	if len(mapper.invalid) > 0 {
		warn(fmt.Sprintf("%s: frontmatter fields not stored: %s", name, strings.Join(mapper.invalid, "; ")))
	}
	fields, dropped := limitFrontmatterFields(mapper.fields)
	if len(dropped) > 0 {
		warn(fmt.Sprintf("%s: a document holds at most %d metadata fields or %d KiB of them; not stored: %s", name, maxMetadataFields, maxMetadataBytes>>10, strings.Join(dropped, ", ")))
	}
	result.fields = fields
	return result
}

func yamlErrorText(err error) string {
	return strings.TrimPrefix(err.Error(), "yaml: ")
}

func resolveAlias(node *yaml.Node) *yaml.Node {
	for node != nil && node.Kind == yaml.AliasNode {
		node = node.Alias
	}
	return node
}

// frontmatterMapper flattens a YAML mapping into metadata fields.
type frontmatterMapper struct {
	fields      []frontmatterField
	seen        map[string]bool
	invalid     []string
	reserved    []string
	skippedList bool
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

func (m *frontmatterMapper) mapping(node *yaml.Node, prefix string) {
	for i := 0; i+1 < len(node.Content); i += 2 {
		keyNode, valueNode := resolveAlias(node.Content[i]), resolveAlias(node.Content[i+1])
		if keyNode.Kind == yaml.ScalarNode && keyNode.ShortTag() == "!!merge" {
			// A << merge key folds another mapping into this one.
			if valueNode.Kind == yaml.MappingNode {
				m.mapping(valueNode, prefix)
			}
			continue
		}
		if keyNode.Kind != yaml.ScalarNode {
			m.invalid = append(m.invalid, "a name that is not text")
			continue
		}
		name := prefix + keyNode.Value
		m.value(name, valueNode)
	}
}

func (m *frontmatterMapper) value(name string, node *yaml.Node) {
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
		item = resolveAlias(item)
		for i := 0; i+1 < len(item.Content); i += 2 {
			if resolveAlias(item.Content[i]).Value != "at" {
				continue
			}
			if stamp, ok := yamlTimestamp(resolveAlias(item.Content[i+1]), true); ok && stamp.After(latest) {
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
// document's metadata, and returns the names of the fields it left out.
func limitFrontmatterFields(fields []frontmatterField) ([]frontmatterField, []string) {
	ordered := slices.Clone(fields)
	slices.SortStableFunc(ordered, func(a, b frontmatterField) int {
		return frontmatterPriority(a.name) - frontmatterPriority(b.name)
	})
	room := maxMetadataFields - len(fileMetadataFields)
	var dropped []string
	if len(ordered) > room {
		for _, field := range ordered[room:] {
			dropped = append(dropped, field.name)
		}
		ordered = ordered[:room]
	}
	// The file's own fields take well under a kilobyte; what is left of the
	// 64 KiB goes to the frontmatter in the same order.
	budget := maxMetadataBytes - 1024
	kept := ordered[:0]
	for _, field := range ordered {
		encoded, err := json.Marshal(map[string]httpapi.MetadataValue{field.name: field.value})
		if err != nil || len(encoded) > budget {
			dropped = append(dropped, field.name)
			continue
		}
		budget -= len(encoded)
		kept = append(kept, field)
	}
	return kept, dropped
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
func (c *frontmatterConfig) describedDiffers(file uploadFile, remote remoteDocument) (bool, error) {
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
		result := quiet.extractFrontmatter(file.key, head, func(string) {})
		firstLine = result.firstLine
		for _, field := range result.fields {
			expected[field.name] = comparableMetadata(taggedMetadataValue(field.value))
		}
	}
	// A document that is not searchable reports no first line.
	if remote.searchFromLine != 0 && remote.searchFromLine != firstLine {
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
