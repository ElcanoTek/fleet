package genui

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestNormalizeRepairsPresentationOnly(t *testing.T) {
	t.Parallel()
	in := `{"title":"T","description":null,"components":[
		{"type":"section","title":null,"collapsed":null,"children":[{"type":"callout","tone":" warning\n","title":null,"text":"a < b & c"}]},
		{"type":"tabs","variant":"steps ","tabs":[{"label":"One","children":[{"type":"text","text":"x","tone":null}]}]},
		{"type":"status_list","items":[{"status":" pass","label":"ok","detail":null}]},
		{"type":"chart","kind":"bar ","labels":["a"],"unit":null,"series":[{"name":"n","values":[12345678901234567890]}]},
		{"type":"table","columns":[{"key":"k","label":null,"align":" right "}],"rows":[{"k":null}]},
		{"type":"repeater","id":"r","add_label":null,"fields":[{"type":"number","id":"n","prefix":null,"value":0.10}]}]}`
	want := `{"title":"T","components":[
		{"type":"section","children":[{"type":"callout","tone":"warning","text":"a < b & c"}]},
		{"type":"tabs","variant":"steps","tabs":[{"label":"One","children":[{"type":"text","text":"x"}]}]},
		{"type":"status_list","items":[{"status":"pass","label":"ok"}]},
		{"type":"chart","kind":"bar","labels":["a"],"series":[{"name":"n","values":[12345678901234567890]}]},
		{"type":"table","columns":[{"key":"k","align":"right"}],"rows":[{"k":null}]},
		{"type":"repeater","id":"r","fields":[{"type":"number","id":"n","value":0.10}]}]}`
	out, changed := Normalize([]byte(in))
	if !changed {
		t.Fatal("nothing changed")
	}
	var got, exp any
	if json.Unmarshal(out, &got) != nil || json.Unmarshal([]byte(want), &exp) != nil || !reflect.DeepEqual(got, exp) {
		t.Fatalf("got %s", out)
	}
	if again, changed := Normalize(out); changed || string(again) != string(out) {
		t.Error("a normalized card changed again")
	}
}

// Whatever decides what a card asks, sends or allows is never touched, valid
// or not: each spec comes back byte for byte, and the wrong ones are refused.
func TestNormalizeLeavesBehaviourAlone(t *testing.T) {
	t.Parallel()
	const input = `{"type":"text_input","id":"a"}`
	card := func(comps, rest string) string { return `{"title":"T","components":[` + comps + `]` + rest + `}` }
	for name, spec := range map[string]string{
		"action kind":      card(input, `,"actions":[{"id":"go","label":"Go","kind":" submit "}]`),
		"action style":     card(input, `,"actions":[{"id":"go","label":"Go","style":"danger "}]`),
		"action confirm":   card(input, `,"actions":[{"id":"go","label":"Go","confirm":null}]`),
		"action validate":  card(input, `,"actions":[{"id":"go","label":"Go","validate":null}]`),
		"no submit action": card(input, ``),
		"actions null":     card(input, `,"actions":null`),
		"field errors":     card(input, `,"field_errors":[{"field":"a","message":null}],"actions":[{"id":"go","label":"Go"}]`),
		"replaces":         card(`{"type":"divider"}`, `,"replaces":" c1 "`),
		"panel":            card(`{"type":"divider"}`, `,"panel":" sales"`),
		"padded id":        card(`{"type":"text_input","id":" a "}`, `,"actions":[{"id":"go","label":"Go"}]`),
		"required null":    card(`{"type":"text_input","id":"a","required":null}`, `,"actions":[{"id":"go","label":"Go"}]`),
		"disabled null":    card(`{"type":"text_input","id":"a","disabled":null}`, `,"actions":[{"id":"go","label":"Go"}]`),
		"visible_if null":  card(`{"type":"text","text":"x","visible_if":null}`, ``),
		"padded format":    card(`{"type":"text_input","id":"a","format":"email "}`, `,"actions":[{"id":"go","label":"Go"}]`),
		"table select":     card(`{"type":"table","id":"t","select":"single ","row_key":"k","columns":[{"key":"k"}],"rows":[{"k":"1"}]}`, `,"actions":[{"id":"go","label":"Go"}]`),
		"bound null":       card(`{"type":"number","id":"a","min":null}`, `,"actions":[{"id":"go","label":"Go"}]`),
		"required text":    card(`{"type":"heading","text":null}`, ``),
		"required status":  card(`{"type":"status_list","items":[{"status":null,"label":"x"}]}`, ``),
		"wrong enum":       card(`{"type":"callout","text":"x","tone":" loud "}`, ``),
		"component type":   card(`{"type":" divider "}`, ``),
		"not JSON":         `{"title":`,
	} {
		out, changed := Normalize([]byte(spec))
		if changed || string(out) != spec {
			t.Errorf("%s: changed to %s", name, out)
		}
		if _, issues := Validate(out); len(issues) == 0 && name != "actions null" {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestIssueCodes(t *testing.T) {
	t.Parallel()
	const act = `,"actions":[{"id":"go","label":"Go"}]`
	for _, tc := range []struct {
		code IssueCode
		spec string
	}{
		{CodeInvalidJSON, `[`},
		{CodeMissingTitle, `{"components":[{"type":"divider"}]}`},
		{CodeMissingComponents, `{"title":"T"}`},
		{CodeUnknownTopLevelKey, `{"title":"T","components":[{"type":"divider"}],"card":{}}`},
		{CodeUnknownComponentType, `{"title":"T","components":[{"type":"marquee"}]}`},
		{CodeUnknownProperty, `{"title":"T","components":[{"type":"divider","color":"red"}]}`},
		{CodeMissingRequiredProperty, `{"title":"T","components":[{"type":"heading"}]}`},
		{CodeInvalidEnum, `{"title":"T","components":[{"type":"callout","text":"x","tone":"loud"}]}`},
		{CodeInvalidType, `{"title":"T","components":[{"type":"heading","text":1}]}`},
		{CodeMissingInputID, `{"title":"T","components":[{"type":"toggle"}]` + act + `}`},
		{CodeInvalidID, `{"title":"T","components":[{"type":"toggle","id":"a-b"}]` + act + `}`},
		{CodeDuplicateID, `{"title":"T","components":[{"type":"toggle","id":"a"},{"type":"toggle","id":"a"}]` + act + `}`},
		{CodeDuplicateValue, `{"title":"T","components":[{"type":"select","id":"a","options":["x","x"]}]` + act + `}`},
		{CodeMissingSubmitAction, `{"title":"T","components":[{"type":"toggle","id":"a"}]}`},
		{CodeInvalidExpression, `{"title":"T","components":[{"type":"text","text":"{{ nope }}"}]}`},
		{CodeLimitExceeded, `{"title":"T","components":[{"type":"columns","children":[{"type":"divider"},{"type":"divider"},{"type":"divider"},{"type":"divider"},{"type":"divider"}]}]}`},
		{CodeInvalidValue, `{"title":"T","components":[{"type":"link","text":"x","url":"http://h"}]}`},
	} {
		_, issues := Validate([]byte(tc.spec))
		found := false
		for _, is := range issues {
			found = found || is.Code == tc.code
			if is.Code == "" {
				t.Errorf("%s: an issue has no code: %v", tc.code, is)
			}
		}
		if !found {
			t.Errorf("want %s, got %v", tc.code, issues)
		}
	}
	if got := (Issue{Code: CodeMissingTitle, Path: "title", Message: "required"}).String(); got != "[missing_title] title: required" {
		t.Errorf("String() = %q", got)
	}
}
