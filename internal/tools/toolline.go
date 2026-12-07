package tools

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// ToolLine returns the status line for one tool call.
//
//   - "all" and "new" give `{emoji} {tool}: "{preview}"`, with the preview
//     cut to limit characters, or `{emoji} {tool}...` with no preview.
//     A limit of 0 or less uses 40.
//   - "verbose" gives `{emoji} {tool}({keys})` and the JSON arguments on the
//     next line. Empty arguments give the short form with the full preview.
func ToolLine(mode, tool, preview, args string, limit int) string {
	preview = oneLine(preview)
	emoji := Emoji(tool)
	if mode == "verbose" {
		if keys, compact, ok := argKeys(args); ok {
			return fmt.Sprintf("%s %s(%s)\n%s", emoji, tool, strings.Join(keys, ", "), compact)
		}
	} else {
		preview = cutToolPreview(preview, limit)
	}
	if preview == "" {
		return emoji + " " + tool + "..."
	}
	return fmt.Sprintf("%s %s: \"%s\"", emoji, tool, preview)
}

// cutToolPreview cuts s to limit characters. A limit of 0 or less uses
// previewMax. ArgPreview keeps its own rule for a limit of 0.
func cutToolPreview(s string, limit int) string {
	if limit <= 0 {
		limit = previewMax
	}
	return cutPreview(s, limit)
}

// argKeys returns the top-level keys of a JSON object in their order, and
// the compact JSON. ok is false for an empty object or a value that is not an
// object.
func argKeys(args string) (keys []string, compact string, ok bool) {
	var buf bytes.Buffer
	if err := json.Compact(&buf, []byte(args)); err != nil {
		return nil, "", false
	}
	dec := json.NewDecoder(strings.NewReader(args))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, "", false
	}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, "", false
		}
		k, _ := t.(string)
		keys = append(keys, k)
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return nil, "", false
		}
	}
	return keys, buf.String(), len(keys) > 0
}
