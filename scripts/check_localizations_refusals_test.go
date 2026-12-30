// Copyright (c) 2026 ElcanoTek
// SPDX-License-Identifier: MIT

package scripts

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/sched/budget"
	"github.com/ElcanoTek/fleet/internal/sched/models"
	"github.com/ElcanoTek/fleet/internal/settings"
	"github.com/ElcanoTek/fleet/internal/store"
)

// #2105 QA: in Spanish and Portuguese, the monthly spend limit's save error
// and the Settings → Admin → Features refusals showed in English, because the
// words came from packages the inventory did not read. These are the real
// refusals, built by the code that sends them; each must be a known message
// (or a known wrapper around one) with both translations.
func TestBackendErrorCatalogKnowsRefusalsFromOutsideTheHandlers(t *testing.T) {
	root := repoRoot(t)
	known := readKnownMessages(t, root)

	svc := newSettingsService(t)
	ctx := context.Background()
	var refusals []string
	for _, attempt := range []struct{ key, value string }{
		{"monthly_soft_spend_limit_usd", "abc"},
		{"monthly_soft_spend_limit_usd", "-5"},
		{"approval_timeout_seconds", "5"},
		{"approval_timeout_seconds", "soon"},
		{"auto_title_enabled", "maybe"},
		{"pii_redaction_mode", "loud"},
		{"guardrail_url", "ftp://detector"},
		{"default_model", "gpt"},
	} {
		_, err := svc.Set(ctx, attempt.key, attempt.value, "admin@example.com")
		if !errors.Is(err, settings.ErrInvalidValue) {
			t.Fatalf("Set(%s, %q) = %v, want an invalid-value refusal", attempt.key, attempt.value, err)
		}
		inner := strings.TrimPrefix(err.Error(), settings.ErrInvalidValue.Error()+": ")
		refusals = append(refusals, err.Error(), inner)
	}
	if _, err := svc.Set(ctx, "no_such_setting", "1", "admin@example.com"); err == nil {
		t.Fatal("Set accepted an unknown key")
	} else {
		refusals = append(refusals, err.Error())
	}
	applyErr := &settings.ApplyError{Key: "guardrail_mode", Err: errors.New("guardrail mode block requires guardrail_url: guardrail detector URL is required")}
	refusals = append(refusals, applyErr.Error(), "guardrail mode block requires guardrail_url: guardrail detector URL is required", "guardrail detector URL is required")

	for _, create := range []models.BudgetCreate{
		{Scope: "team", Window: "month", PrincipalID: "a@example.com"},
		{Scope: "user", Window: "year", PrincipalID: "a@example.com"},
		{Scope: "user", Window: "month", PrincipalID: "a@example.com"},
		{Scope: "user", Window: "month", PrincipalID: "a@example.com", HardUSD: ptr(1.0), Stops: "chats"},
		{Scope: "user", Window: "month", PrincipalID: "a@example.com", SoftUSD: ptr(5.0), HardUSD: ptr(1.0)},
	} {
		if err := create.Validate(); err == nil {
			t.Fatalf("%+v validated", create)
		} else {
			refusals = append(refusals, err.Error())
		}
	}
	refusals = append(refusals,
		(&budget.InvalidPrincipalError{Scope: "user", PrincipalID: "ghost@example.com", Reason: budget.PrincipalNotFound}).Error(),
		(&budget.InvalidPrincipalError{Scope: "key", PrincipalID: "k1", Reason: budget.PrincipalInactive}).Error(),
		(&budget.ExceededError{
			Budget:   models.Budget{Scope: "user", PrincipalID: "a@example.com", Window: "month"},
			SpendUSD: 12.5, LimitUSD: ptr(10.0), WindowEnd: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC),
		}).Error(),
		(&budget.ExceededError{
			Budget: models.Budget{Scope: "user", PrincipalID: "a@example.com", Window: "month"}, WindowEnd: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC),
		}).SkipReason(),
		(&budget.ExceededError{Budget: models.Budget{Scope: "user", PrincipalID: "a@example.com", Window: "month"}}).EndReason(),
	)

	// The chat composer's check of the chosen model, which a refused turn
	// also carries (turn.error "resolve model: …").
	resolver, err := agentcore.NewModelResolverWithProviders([]agentcore.ProviderConfig{{
		Name: "openrouter", Type: agentcore.ProviderTypeOpenRouter, APIKey: "placeholder-not-a-key", Models: []string{"acme/listed"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	for _, slug := range []string{"", "acme/x1"} {
		if _, err := resolver.CheckModelRoute(slug); err == nil {
			t.Fatalf("model %q routed", slug)
		} else {
			refusals = append(refusals, err.Error())
		}
	}

	for _, refusal := range refusals {
		if !known.matches(refusal) {
			t.Errorf("%q reaches the screen but is no known message: run cd web && npm run gen:localizations and translate it", refusal)
		}
	}
}

type knownMessages struct {
	exact     map[string]bool
	templates []*regexp.Regexp
	// formats are the templates again, each slot shaped by its verb, for
	// translatedWhole.
	formats []knownFormat
}

type knownFormat struct {
	pattern *regexp.Regexp
	fields  []string
}

func (k knownMessages) matches(message string) bool {
	if k.exact[message] {
		return true
	}
	for _, template := range k.templates {
		if template.MatchString(message) {
			return true
		}
	}
	return false
}

// readKnownMessages reads the browser's inventory, keeping only the entries
// both catalogs translate.
func readKnownMessages(t *testing.T, root string) knownMessages {
	t.Helper()
	var inventory localizedErrors
	readJSON(t, filepath.Join(root, "web/src/app/lib/i18n/backend-messages.json"), &inventory)
	var es, pt map[string]string
	readJSON(t, filepath.Join(root, "web/src/app/lib/i18n/es.json"), &es)
	readJSON(t, filepath.Join(root, "web/src/app/lib/i18n/pt.json"), &pt)
	translated := func(message string) bool { return es[message] != "" && pt[message] != "" }
	known := knownMessages{exact: map[string]bool{}}
	for _, message := range inventory.Exact {
		if translated(message) {
			known.exact[message] = true
		}
	}
	slot := regexp.MustCompile(`\{\d+\}`)
	for _, format := range inventory.Formatted {
		if !translated(format.Message) {
			continue
		}
		parts := slot.Split(format.Message, -1)
		for index, part := range parts {
			parts[index] = regexp.QuoteMeta(part)
		}
		known.templates = append(known.templates, regexp.MustCompile("^"+strings.Join(parts, "(.+)")+"$"))
		shaped := parts[0]
		for index, field := range format.Fields {
			shaped += verbPattern(field) + parts[index+1]
		}
		known.formats = append(known.formats, knownFormat{pattern: regexp.MustCompile("^" + shaped + "$"), fields: format.Fields})
	}
	return known
}

// verbPattern is what Go prints for a verb, as the browser reads it
// (errors.ts fits): digits for %d, one quoted string for %q, and anything
// for the rest.
func verbPattern(field string) string {
	switch {
	case strings.HasSuffix(field, "d"):
		return `(-?\d+)`
	case strings.HasSuffix(field, "q"):
		return `("(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'|` + "`[^`]*`" + `|\[.*?\])`
	default:
		return `(.+?)`
	}
}

var oneToken = regexp.MustCompile(`^\S+$`)

// translatedWhole reports whether the browser shows message wholly in the
// person's language: an exact known message, or a known template whose every
// capture is a value the browser keeps as it is (a number, a quoted string,
// one token such as a setting key or "5m0s") or, for a %v or %w, a message
// it translates whole in turn. A capture that holds words, such as Go's or a
// library's text inside "invalid cron expression %q: %s", is shown in
// English inside a translated sentence, and fails.
func (k knownMessages) translatedWhole(message string, depth int) bool {
	if k.exact[message] {
		return true
	}
	if depth == 0 {
		return false
	}
	for _, format := range k.formats {
		values := format.pattern.FindStringSubmatch(message)
		if values == nil {
			continue
		}
		whole := true
		for index, field := range format.fields {
			value := values[index+1]
			switch {
			case strings.HasSuffix(field, "d"), strings.HasSuffix(field, "q"), oneToken.MatchString(value):
			case field == "%v" || field == "%w":
				whole = whole && k.translatedWhole(value, depth-1)
			default:
				whole = false
			}
		}
		if whole {
			return true
		}
	}
	return false
}

// QA #2102 follow-up: a patrol schedule the server refuses came back in
// Spanish or Portuguese around the cron parser's own English ("expresión
// cron "61 * * * *" no válida: end of range (61) above maximum (59): 61"),
// and some of the administrator's patrol and chat refusals were no known
// message at all. These are the real refusals, built by the code that sends
// them: every schedule refused in the server's recorded verdicts (the
// patrol forms, the Launchpad, Settings → Personas and the administrator's
// schedule edit all reach validateAndComputeNextCron), the same schedules as
// a persona's suggested patrol, the refusals the administrator's chat routes
// answer as they are (isAdminChatRefusal), and a background task's refused
// recurrence as recorded from the task create path. Each must read wholly in
// the person's language.
func TestScheduleRefusalsAreKnownMessages(t *testing.T) {
	root := repoRoot(t)
	known := readKnownMessages(t, root)

	var recorded struct {
		Cases []struct {
			Name     string `json:"name"`
			Cron     string `json:"cron"`
			Timezone string `json:"timezone"`
			Now      string `json:"now"`
			Accepted bool   `json:"accepted"`
			Rule     string `json:"rule"`
		} `json:"cases"`
	}
	readJSON(t, filepath.Join(root, "testdata/contracts/patrol-schedule-rules.json"), &recorded)
	var refusals []string
	for _, c := range recorded.Cases {
		if c.Accepted {
			continue
		}
		now, err := time.Parse(time.RFC3339, c.Now)
		if err != nil {
			t.Fatal(err)
		}
		_, _, _, err = store.PreviewChatScheduleCron(c.Cron, c.Timezone, now, 1)
		if err == nil {
			// The cadence rule looks ahead from now; PreviewChatScheduleCron
			// is checked at the recorded instant, so a refused case refuses.
			t.Fatalf("%s: %q in %q was accepted", c.Name, c.Cron, c.Timezone)
		}
		refusals = append(refusals, err.Error())
		if c.Rule == "cadence" {
			// A persona's patrol is checked from the real now, where the
			// recorded instant's daylight-saving change may be out of view.
			continue
		}
		// The same schedule as a persona's suggested patrol. Its input is
		// checked before the store is touched, and the name (checked next)
		// is not one, so a zero Store serves.
		_, err = new(store.Store).CreateUserPersona(context.Background(), "a@example.com", store.UserPersonaInput{
			Name: "not a name", DisplayName: "Desk", Instructions: "Watch the desk.",
			Patrols: []store.UserPersonaPatrol{{Title: "Desk: EU", Prompt: "Check it.", Cron: c.Cron, Timezone: c.Timezone}},
		})
		switch {
		case errors.Is(err, store.ErrUserPersonaInvalid) && strings.Contains(err.Error(), `patrol "Desk: EU": `):
			refusals = append(refusals, err.Error())
		case strings.TrimSpace(c.Timezone) == "" && errors.Is(err, store.ErrUserPersonaInvalid):
			// A persona's patrol always has a zone (blank is its default),
			// so a CRON_TZ= prefix never names one: the patrol passed.
		default:
			t.Fatalf("%s: persona patrol %q in %q: %v, want the patrol's refusal", c.Name, c.Cron, c.Timezone, err)
		}
	}
	if len(refusals) < 70 {
		t.Fatalf("only %d schedule refusals built from the recording: inspect it", len(refusals))
	}
	// A background task's refused recurrence, as the task server words it
	// (the Operations Center's task form shows it). internal/sched/handlers
	// TestTaskRecurrenceRulesContract records each message from the create
	// path and fails when the recording is stale, so these are the real ones.
	var tasks struct {
		Cases []struct {
			Error string `json:"error"`
		} `json:"cases"`
	}
	readJSON(t, filepath.Join(root, "testdata/contracts/task-recurrence-rules.json"), &tasks)
	taskRefusals := 0
	for _, c := range tasks.Cases {
		if c.Error != "" {
			refusals = append(refusals, c.Error)
			taskRefusals++
		}
	}
	if taskRefusals < 30 {
		t.Fatalf("only %d task recurrence refusals in the recording: inspect it", taskRefusals)
	}
	for _, refusal := range []error{
		store.ErrChatScheduleAmbiguous, store.ErrAdminChatAmbiguous, store.ErrAdminChatNotAllowed,
		store.ErrAdminLockdownKeepsModel, store.ErrAdminNoteEmpty, store.ErrAdminNoteTooLong, store.ErrAdminChatState,
	} {
		refusals = append(refusals, refusal.Error())
	}

	for _, refusal := range refusals {
		if !known.translatedWhole(refusal, 5) {
			t.Errorf("%q reaches the screen but is not translated whole: send words of fleet's own (for a cron expression, cronParseRefusal's), run cd web && npm run gen:localizations and translate them", refusal)
		}
	}
}

func readJSON(t *testing.T, path string, into any) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, into); err != nil {
		t.Fatal(err)
	}
}

func ptr[T any](v T) *T { return &v }

// newSettingsService is the real settings service over an in-memory store,
// with a default and a no-op hook for every registered setting.
func newSettingsService(t *testing.T) *settings.Service {
	t.Helper()
	defaults := map[string]string{}
	hooks := map[string]settings.ApplyFunc{}
	for _, spec := range settings.Registry() {
		switch spec.Kind {
		case settings.KindBool:
			defaults[spec.Key] = "false"
		case settings.KindEnum:
			defaults[spec.Key] = spec.Enum[0]
		case settings.KindModel:
			defaults[spec.Key] = "provider/model"
		case settings.KindURL:
			defaults[spec.Key] = ""
		default:
			defaults[spec.Key] = "0"
		}
		hooks[spec.Key] = func(string, bool) error { return nil }
	}
	svc, err := settings.NewService(memorySettings{}, defaults, hooks)
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

type memorySettings struct{}

func (memorySettings) WorkspaceSettings(context.Context) (map[string]store.WorkspaceSetting, error) {
	return map[string]store.WorkspaceSetting{}, nil
}

func (memorySettings) SetWorkspaceSetting(_ context.Context, key, value, updatedBy string) (store.WorkspaceSetting, error) {
	return store.WorkspaceSetting{Key: key, Value: value, UpdatedBy: updatedBy}, nil
}

func (memorySettings) DeleteWorkspaceSetting(context.Context, string) error { return nil }
