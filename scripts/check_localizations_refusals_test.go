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
	}
	return known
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
