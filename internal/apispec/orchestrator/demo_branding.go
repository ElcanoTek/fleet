package orchestrator

import "github.com/ElcanoTek/fleet/internal/apispec"

// demoBrandingFields is httpapi's demoOverrides: what a demo rebrand sets.
func demoBrandingFields() *apispec.Schema {
	names := []string{
		"app_name", "login_title", "login_tagline", "spinner_style",
		"primary_color", "accent_color", "light_bg", "dark_bg",
	}
	props := make([]apispec.Property, 0, len(names))
	for _, name := range names {
		props = append(props, apispec.Prop(name, apispec.Typed("string")))
	}
	return apispec.Object(props...)
}

// demoBrandingResponses is the state every /admin/demo-branding route answers
// with, plus its refusals.
func demoBrandingResponses(refusals ...string) []apispec.Response {
	out := make([]apispec.Response, 0, len(refusals)+2)
	out = append(out, apispec.OK("200", "The rebrand now in effect.", apispec.JSON(apispec.Object(
		apispec.Prop("enabled", apispec.Typed("boolean")),
		apispec.Prop("overrides", demoBrandingFields()),
		apispec.Prop("defaults", demoBrandingFields()),
		apispec.Prop("has_logo", apispec.Typed("boolean")),
		apispec.Prop("logo_url", apispec.Typed("string")),
		apispec.Prop("revision", apispec.Typed("integer")),
	))))
	for _, code := range append(refusals, "404") {
		out = append(out, apispec.RefResponse(code, "Error"))
	}
	return out
}
