package genui

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
)

// Presentation slips a model makes that have one possible reading: a padded
// enum (" success") and an optional label written as null instead of left out.
// Normalize repairs only the properties named here, which change how a card
// looks. Everything that decides what a card asks, sends or allows (ids,
// values, options, bounds, conditions, actions, confirm, field_errors,
// auto_submit, …) is left for Validate to refuse: a guess there would change
// the meaning of the user's answer.
var (
	presentationEnums = map[string]bool{"tone": true, "variant": true, "align": true,
		// chart kind and status_list status; actions are never visited.
		"kind": true, "status": true}
	presentationProps = map[string]bool{
		"tone": true, "variant": true, "align": true,
		"title": true, "description": true, "label": true, "caption": true, "detail": true, "help": true,
		"placeholder": true, "prefix": true, "suffix": true, "unit": true, "language": true, "markdown": true,
		"collapsible": true, "collapsed": true,
		"item_label": true, "add_label": true, "include_label": true, "exclude_label": true,
	}
)

// Normalize returns raw with those slips repaired and whether anything
// changed; when nothing did, raw itself is returned. It never fails: a payload
// it cannot read is returned as it is, for Validate to report.
func Normalize(raw []byte) ([]byte, bool) {
	if len(raw) > MaxSpecBytes {
		return raw, false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber() // numbers keep their exact text
	var top map[string]any
	if dec.Decode(&top) != nil || dec.More() {
		return raw, false
	}
	changed := false
	if d, ok := top["description"]; ok && d == nil {
		delete(top, "description")
		changed = true
	}
	if normalizeComponents(top["components"], 1) {
		changed = true
	}
	if !changed {
		return raw, false
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if enc.Encode(top) != nil {
		return raw, false
	}
	return bytes.TrimSpace(out.Bytes()), true
}

func normalizeComponents(list any, depth int) bool {
	items, _ := list.([]any)
	if depth > MaxDepth {
		return false
	}
	changed := false
	for _, it := range items {
		obj, _ := it.(map[string]any)
		typ, _ := obj["type"].(string)
		if spec, ok := components[typ]; ok && normalizeProps(spec.props, obj, depth) {
			changed = true
		}
	}
	return changed
}

// normalizeProps repairs one object against its catalog entry and visits the
// components and entries inside it.
func normalizeProps(props map[string]prop, obj map[string]any, depth int) bool {
	changed := false
	for k, pr := range props {
		val, present := obj[k]
		if !present {
			continue
		}
		switch pr.kind {
		case kChildren:
			changed = normalizeComponents(val, depth+1) || changed
			continue
		case kObjects:
			entries, _ := val.([]any)
			for _, e := range entries {
				if entry, ok := e.(map[string]any); ok {
					changed = normalizeProps(pr.items, entry, depth) || changed
				}
			}
			continue
		default:
			// A plain value: repaired below when it is presentation.
		}
		if val == nil && !pr.required && presentationProps[k] {
			delete(obj, k)
			changed = true
			continue
		}
		s, isString := val.(string)
		if trimmed := strings.TrimSpace(s); isString && pr.kind == kEnum && presentationEnums[k] && trimmed != s && slices.Contains(pr.enum, trimmed) {
			obj[k] = trimmed
			changed = true
		}
	}
	return changed
}
