package admincli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/ElcanoTek/fleet/internal/config"
	"github.com/ElcanoTek/fleet/internal/plural"
	"github.com/ElcanoTek/fleet/internal/sched/models"
	"github.com/ElcanoTek/fleet/internal/settings"
	"github.com/ElcanoTek/fleet/internal/store"
)

func cmdModel(argv []string) int {
	if len(argv) == 0 {
		fmt.Fprint(os.Stderr, modelUsageText)
		return 1
	}
	switch argv[0] {
	case "help", "-h", "--help":
		fmt.Print(modelUsageText)
		return 0
	case "status", "show", "list":
		return modelStatus(argv[1:])
	case "set":
		return modelRolloutCmd("model set", true, argv[1:])
	case "rollout", "upgrade":
		return modelRolloutCmd("model rollout", false, argv[1:])
	case "reset":
		return modelResetCmd(argv[1:])
	default:
		return errf(1, "unknown model subcommand %q (want status, set, rollout, or reset; see 'fleet model help')", argv[0])
	}
}

type modelRolloutChatStore interface {
	ListConversationsForModelUpdate(ctx context.Context, fromModel string, includeLockdown bool) ([]store.ConversationModelEntry, error)
	RolloutConversationModel(ctx context.Context, model, fromModel string, includeLockdown, notify bool) (store.ConversationModelRolloutResult, error)
}

type modelRolloutWorkspaceStore interface {
	WorkspaceSettings(ctx context.Context) (map[string]store.WorkspaceSetting, error)
	SetWorkspaceSetting(ctx context.Context, key, value, updatedBy string) (store.WorkspaceSetting, error)
	DeleteWorkspaceSetting(ctx context.Context, key string) error
}

type modelRolloutTaskStore interface {
	RolloutTaskModels(ctx context.Context, opts models.TaskModelRollout, dryRun bool) (models.TaskModelRolloutResult, error)
}

func resolveEffectiveBoxTiers(ctx context.Context, chatSt any) (defaultModel, taskModel, fallbackModel string, err error) {
	defTier, taskTier, fbTier, err := resolveBoxTierDetails(ctx, chatSt, nil)
	if err != nil {
		return "", "", "", err
	}
	return defTier.Value, taskTier.Value, fbTier.Value, nil
}

func validateCLIModelSlug(flagName, raw string) (string, error) {
	v, err := settings.Validate(settings.Spec{Key: flagName, Kind: settings.KindModel}, raw)
	if err != nil || len(v) > 200 {
		return "", fmt.Errorf("--%s: want a model slug like provider/model, got %q", flagName, raw)
	}
	return v, nil
}

func modelRolloutCmd(name string, defaultSetTiers bool, argv []string) int {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	dbURL := fs.String("database-url", "", "Postgres DSN (default: DATABASE_URL)")
	model := fs.String("model", "", "primary model slug for both live chats and scheduled/recurring tasks")
	chatModel := fs.String("chat-model", "", "primary model slug for live chats only (overrides --model for chats)")
	taskModel := fs.String("task-model", "", "primary model slug for scheduled/recurring tasks only (overrides --model for tasks)")
	fallback := fs.String("fallback-model", "", "fallback model slug ('' clears task fallback_model to NULL when --set-workspace-tiers=false)")
	fromModel := fs.String("from-model", "", "only update chats and task primary models currently pinned to this slug")
	fromFallback := fs.String("from-fallback-model", "", "only update task fallback_model currently pinned to this slug")
	chats := fs.Bool("chats", true, "include live chat conversations in the rollout")
	tasks := fs.Bool("tasks", true, "include scheduled and recurring tasks in the rollout")
	rollout := fs.Bool("rollout", true, "roll out model changes to existing chats and/or tasks (false updates workspace_settings tiers only)")
	notify := fs.Bool("notify", true, "insert a UI-only model upgrade notice into active (non-empty) chats whose model changes")
	recurringOnly := fs.Bool("recurring-only", false, "restrict task updates to recurring cron tasks")
	setTiers := fs.Bool("set-workspace-tiers", defaultSetTiers, "persist tier overrides in workspace_settings and hot-reload the running server")
	serverAddr := fs.String("server", "", "orchestrator address for live tier reload (default FLEET_ORCHESTRATOR_ADDR or 127.0.0.1:8000)")
	adminKey := fs.String("admin-key", "", "admin API key for live tier reload (default ADMIN_API_KEY env or fleet.env)")
	offline := fs.Bool("offline", false, "persist workspace_settings without notifying a running server (use only when fleet serve is stopped)")
	dryRun := fs.Bool("dry-run", false, "preview changes without writing")
	noConfirm := fs.Bool("no-confirm", false, "skip interactive confirmation")
	yes := fs.Bool("yes", false, "skip interactive confirmation (alias for --no-confirm)")
	shortYes := fs.Bool("y", false, "skip interactive confirmation (shorthand for --yes)")
	asJSON := fs.Bool("json", false, "emit structured JSON result on stdout")
	if err := fs.Parse(argv); err != nil {
		return 1
	}
	if fs.NArg() > 0 {
		return errf(1, "unexpected positional argument %q", fs.Arg(0))
	}

	opts := modelRolloutOptions{
		model:             optionalFlag(fs, "model", model),
		chatModel:         optionalFlag(fs, "chat-model", chatModel),
		taskModel:         optionalFlag(fs, "task-model", taskModel),
		fallbackModel:     optionalFlag(fs, "fallback-model", fallback),
		fromModel:         strings.TrimSpace(*fromModel),
		fromFallbackModel: strings.TrimSpace(*fromFallback),
		chatsSet:          flagWasSet(fs, "chats"),
		chats:             *chats,
		tasksSet:          flagWasSet(fs, "tasks"),
		tasks:             *tasks,
		rolloutSet:        flagWasSet(fs, "rollout"),
		rollout:           *rollout,
		notify:            *notify,
		recurringOnly:     *recurringOnly,
		setWorkspaceTiers: *setTiers,
		serverAddr:        *serverAddr,
		adminKey:          *adminKey,
		offline:           *offline,
		dryRun:            *dryRun,
		noConfirm:         *noConfirm || *yes || *shortYes,
		asJSON:            *asJSON,
	}

	dsn, err := chatDSN(*dbURL)
	if err != nil {
		return errf(1, "%v", err)
	}
	chatSt, err := openChatStoreDSN(dsn)
	if err != nil {
		return errf(1, "open chat DB: %v", err)
	}
	defer chatSt.Close()

	schedSt, code := openSchedStorage(*dbURL)
	if schedSt == nil {
		return code
	}
	defer schedSt.Close()

	return runModelRollout(context.Background(), chatSt, schedSt, os.Stdout, os.Stderr, opts)
}

type modelRolloutOptions struct {
	model             *string
	chatModel         *string
	taskModel         *string
	fallbackModel     *string
	fromModel         string
	fromFallbackModel string
	chatsSet          bool
	chats             bool
	tasksSet          bool
	tasks             bool
	rolloutSet        bool
	rollout           bool
	notify            bool
	recurringOnly     bool
	setWorkspaceTiers bool
	serverAddr        string
	adminKey          string
	offline           bool
	dryRun            bool
	noConfirm         bool
	asJSON            bool
}

func (o *modelRolloutOptions) normalizeDefaults() {
	if !o.chatsSet {
		o.chats = true
	}
	if !o.tasksSet {
		o.tasks = true
	}
	if !o.rolloutSet {
		o.rollout = true
	}
}

func (o modelRolloutOptions) hasAnyModelFlag() bool {
	return o.model != nil || o.chatModel != nil || o.taskModel != nil || o.fallbackModel != nil
}

// reachesAllOn reports whether a rollout with these options reaches every
// chat and task primary on model (on any model, when model is ""). Only such
// a rollout may clear a pending fallback marker: --chats=false,
// --tasks=false, --recurring-only or another --from-model leave some of them
// behind for a later run.
func (o modelRolloutOptions) reachesAllOn(model string) bool {
	return o.chats && o.tasks && !o.recurringOnly && (o.fromModel == "" || o.fromModel == model)
}

// tierAction describes a single workspace_settings write (set==true) or delete (set==false).
type tierAction struct {
	key   string
	set   bool
	value string
}

type modelRolloutPlan struct {
	tierActions          []tierAction
	pendingFallbackFrom  string
	clearPendingFallback bool
	chatTarget           string
	chatFrom             string
	includeLockdown      bool
	runTasks             bool
	taskRollout          models.TaskModelRollout
}

type cliPendingFallbackStore interface {
	PendingFallbackRolloutFrom(ctx context.Context) (string, bool, error)
	SetPendingFallbackRolloutFrom(ctx context.Context, from string) error
}

func loadCLIPendingFallback(ctx context.Context, chatSt modelRolloutChatStore) (string, error) {
	if ps, ok := chatSt.(cliPendingFallbackStore); ok {
		v, _, err := ps.PendingFallbackRolloutFrom(ctx)
		return v, err
	}
	return "", nil
}

func saveCLIPendingFallback(ctx context.Context, chatSt modelRolloutChatStore, from string) error {
	if ps, ok := chatSt.(cliPendingFallbackStore); ok {
		return ps.SetPendingFallbackRolloutFrom(ctx, from)
	}
	return nil
}

type modelRolloutJSONOutput struct {
	DryRun                bool              `json:"dry_run"`
	WorkspaceTiersUpdated map[string]string `json:"workspace_tiers_updated,omitempty"`
	WorkspaceTiersCleared []string          `json:"workspace_tiers_cleared,omitempty"`
	ChatTargetModel       string            `json:"chat_target_model,omitempty"`
	LockdownIncluded      *bool             `json:"lockdown_included,omitempty"`
	ChatsMatched          int               `json:"chats_matched"`
	ChatsUpdated          int               `json:"chats_updated"`
	ChatsNotified         int               `json:"chats_notified"`
	TaskTargetModel       string            `json:"task_target_model,omitempty"`
	TaskTargetFallback    *string           `json:"task_target_fallback,omitempty"`
	TasksScanned          int               `json:"tasks_scanned"`
	TasksUpdated          int               `json:"tasks_updated"`
	TasksPrimaryUpdated   int               `json:"tasks_primary_updated"`
	TasksFallbackUpdated  int               `json:"tasks_fallback_updated"`
	RecurringTasksUpdated int               `json:"recurring_tasks_updated"`
	PartialError          string            `json:"partial_error,omitempty"`
}

func resolveModelRolloutPlan(ctx context.Context, chatSt modelRolloutChatStore, errW io.Writer, opts modelRolloutOptions) (modelRolloutPlan, int) {
	opts.normalizeDefaults()
	if code := validateRolloutOptionFlags(errW, opts); code != 0 {
		return modelRolloutPlan{}, code
	}
	defTier, taskTier, fbTier, err := resolveBoxTierDetails(ctx, chatSt, nil)
	if err != nil {
		fmt.Fprintf(errW, "read workspace_settings: %v\n", err)
		return modelRolloutPlan{}, 5
	}
	pendingFB, err := loadCLIPendingFallback(ctx, chatSt)
	if err != nil {
		fmt.Fprintf(errW, "read pending fallback rollout state: %v\n", err)
		return modelRolloutPlan{}, 5
	}
	curDefault, curTask, curFallback := defTier.Value, taskTier.Value, fbTier.Value

	validated, code := validateAllModelFlags(errW, opts)
	if code != 0 {
		return modelRolloutPlan{}, code
	}

	plan := buildRolloutPlan(curDefault, curTask, curFallback, pendingFB, taskTier.Source == "follows_default", opts, validated, errW)
	if code := validatePlanSlugs(errW, plan); code != 0 {
		return modelRolloutPlan{}, code
	}
	effDefault, effFallback := effectivePostTierModels(curDefault, curFallback, plan.tierActions)
	plan.includeLockdown = resolveRolloutLockdown(ctx, effDefault, effFallback, errW, plan.chatTarget, opts)
	return plan, 0
}

func validatePlanSlugs(errW io.Writer, plan modelRolloutPlan) int {
	for _, a := range plan.tierActions {
		if !a.set {
			continue
		}
		if _, err := validateCLIModelSlug(a.key, a.value); err != nil {
			fmt.Fprintln(errW, err)
			return 1
		}
	}
	if plan.chatTarget != "" {
		if _, err := validateCLIModelSlug("chat_model", plan.chatTarget); err != nil {
			fmt.Fprintln(errW, err)
			return 1
		}
	}
	if plan.taskRollout.Model != nil {
		if _, err := validateCLIModelSlug("task_model", *plan.taskRollout.Model); err != nil {
			fmt.Fprintln(errW, err)
			return 1
		}
	}
	if plan.taskRollout.FallbackModel != nil && strings.TrimSpace(*plan.taskRollout.FallbackModel) != "" {
		if _, err := validateCLIModelSlug("fallback_model", *plan.taskRollout.FallbackModel); err != nil {
			fmt.Fprintln(errW, err)
			return 1
		}
	}
	return 0
}

func validateRolloutOptionFlags(errW io.Writer, opts modelRolloutOptions) int {
	if opts.chatModel != nil && !opts.chats {
		fmt.Fprintln(errW, "--chat-model cannot be combined with --chats=false")
		return 1
	}
	if opts.taskModel != nil && !opts.tasks {
		fmt.Fprintln(errW, "--task-model cannot be combined with --tasks=false")
		return 1
	}
	if opts.model != nil && !opts.chats && !opts.tasks {
		fmt.Fprintln(errW, "--model cannot be combined with both --chats=false and --tasks=false")
		return 1
	}
	if opts.recurringOnly && !opts.tasks {
		fmt.Fprintln(errW, "--recurring-only cannot be combined with --tasks=false")
		return 1
	}
	if !opts.rollout && !opts.setWorkspaceTiers {
		fmt.Fprintln(errW, "nothing to do: --rollout=false requires --set-workspace-tiers (or 'fleet model set')")
		return 1
	}
	if !opts.chats && !opts.tasks && (!opts.setWorkspaceTiers || opts.fallbackModel == nil) {
		fmt.Fprintln(errW, "nothing to do: both --chats=false and --tasks=false")
		return 1
	}
	if !opts.setWorkspaceTiers {
		return 0
	}
	if !opts.hasAnyModelFlag() {
		fmt.Fprintln(errW, "--set-workspace-tiers (and 'fleet model set') requires at least one of --model, --chat-model, --task-model, or --fallback-model")
		return 1
	}
	if opts.fallbackModel != nil && strings.TrimSpace(*opts.fallbackModel) == "" {
		fmt.Fprintln(errW, "--set-workspace-tiers requires a non-empty --fallback-model (use 'fleet model reset --tier fallback' to clear an override)")
		return 1
	}
	if !opts.dryRun && !opts.offline && resolveAdminKey(opts.adminKey) == "" {
		fmt.Fprintf(errW, "admin key required for live tier reload: pass --admin-key, set ADMIN_API_KEY (in the shell or in %s), or pass --offline if fleet serve is stopped\n", serverEnvFile(""))
		return 1
	}
	return 0
}

type validatedModelSlugs struct {
	model         *string
	chatModel     *string
	taskModel     *string
	fallbackModel *string
}

func validateAllModelFlags(errW io.Writer, opts modelRolloutOptions) (validatedModelSlugs, int) {
	var out validatedModelSlugs
	check := func(name string, src *string) (*string, int) {
		if src == nil {
			return nil, 0
		}
		v, err := validateCLIModelSlug(name, *src)
		if err != nil {
			fmt.Fprintln(errW, err)
			return nil, 1
		}
		return &v, 0
	}
	var code int
	if out.model, code = check("model", opts.model); code != 0 {
		return out, code
	}
	if out.chatModel, code = check("chat-model", opts.chatModel); code != 0 {
		return out, code
	}
	if out.taskModel, code = check("task-model", opts.taskModel); code != 0 {
		return out, code
	}
	if opts.fallbackModel != nil {
		trimmed := strings.TrimSpace(*opts.fallbackModel)
		if trimmed == "" {
			empty := ""
			out.fallbackModel = &empty
		} else if out.fallbackModel, code = check("fallback-model", opts.fallbackModel); code != 0 {
			return out, code
		}
	}
	return out, 0
}

func buildRolloutPlan(curDefault, curTask, curFallback, pendingFallback string, taskFollowedDefault bool, opts modelRolloutOptions, v validatedModelSlugs, errW io.Writer) modelRolloutPlan {
	plan := modelRolloutPlan{
		chatFrom: opts.fromModel,
		taskRollout: models.TaskModelRollout{
			FromModel:         opts.fromModel,
			FromFallbackModel: opts.fromFallbackModel,
			RecurringOnly:     opts.recurringOnly,
		},
	}

	// Effective desired chat primary and task primary when flags are supplied.
	var wantChat, wantTask *string
	if opts.chats {
		if v.chatModel != nil {
			wantChat = v.chatModel
		} else if v.model != nil {
			wantChat = v.model
		}
	}
	if opts.tasks {
		if v.taskModel != nil {
			wantTask = v.taskModel
		} else if v.model != nil {
			wantTask = v.model
		}
	}

	if opts.setWorkspaceTiers {
		plan.tierActions = computeWorkspaceTierActions(curDefault, curTask, taskFollowedDefault, wantChat, wantTask, v.fallbackModel)
	}
	effDefault, _ := effectivePostTierModels(curDefault, curFallback, plan.tierActions)
	tiers := tierShift{curDefault: curDefault, effDefault: effDefault, curTask: curTask, effTask: curTask}
	if opts.setWorkspaceTiers && wantTask != nil {
		tiers.effTask = *wantTask
	}

	if !opts.rollout {
		if opts.setWorkspaceTiers && v.fallbackModel != nil {
			// --rollout=false leaves chats and task primaries on the outgoing
			// fallback, so record it as a failed rollout would: a later rollout
			// of this tier then still moves them instead of finding source and
			// target equal.
			fromFB := outgoingFallback(curFallback, pendingFallback, *v.fallbackModel, tiers)
			plan.pendingFallbackFrom = stagedFallbackRetryFrom(fromFB, *v.fallbackModel, tiers)
		}
		return plan
	}

	if !opts.hasAnyModelFlag() {
		if opts.chats {
			plan.chatTarget = curDefault
			plan.clearPendingFallback = opts.reachesAllOn(pendingFallback)
		}
		if opts.tasks {
			fb := configuredTaskFallbackEnv()
			if fb == "" {
				fb = curFallback
			}
			plan.taskRollout.Model = &curTask
			plan.taskRollout.FallbackModel = &fb
			plan.taskRollout.OnlySetFallbacks = true
			plan.runTasks = true
		}
		return plan
	}

	if wantChat != nil {
		plan.chatTarget = *wantChat
	}
	if wantTask != nil {
		plan.taskRollout.Model = wantTask
		plan.runTasks = true
	}
	if v.fallbackModel != nil {
		fromFB := outgoingFallback(curFallback, pendingFallback, *v.fallbackModel, tiers)
		applyFallbackToPlan(&plan, effDefault, curTask, fromFB, opts, *v.fallbackModel, errW)
		if opts.setWorkspaceTiers {
			plan.pendingFallbackFrom = fallbackRetryFrom(fromFB, *v.fallbackModel, tiers)
			// applyFallbackToPlan moves nothing off fromFB under --from-model.
			plan.clearPendingFallback = opts.reachesAllOn("")
		}
	}
	marker := plan.pendingFallbackFrom
	if marker == "" {
		marker = pendingFallback
	}
	if marker != "" && opts.reachesAllOn(marker) && plan.movesAllOff(marker, tiers) {
		plan.clearPendingFallback = true
	}
	return plan
}

// movesAllOff reports whether the plan moves the chats and task primaries on
// a pending fallback off it. Chats on the default model and task primaries on
// the task model are theirs, not the fallback's to move (applyFallbackToPlan).
func (p modelRolloutPlan) movesAllOff(from string, t tierShift) bool {
	chats := from == t.effDefault || (p.chatTarget != "" && (p.chatFrom == "" || p.chatFrom == from))
	tasks := from == t.effTask || (p.taskRollout.Model != nil && (p.taskRollout.FromModel == "" || p.taskRollout.FromModel == from))
	return chats && tasks
}

// tierShift is the default and task tiers before and after a model change.
type tierShift struct {
	curDefault, effDefault string
	curTask, effTask       string
}

// outgoingFallback is the fallback tier that chats and task primaries are
// left pinned to when the fallback tier becomes target: the current fallback,
// or, when that already equals target (a retry, or the rollout of a tier
// written with --rollout=false), the pending one an earlier change recorded.
func outgoingFallback(curFallback, pending, target string, t tierShift) string {
	if (curFallback == "" || curFallback == target) && fallbackRetryFrom(pending, target, t) != "" {
		return pending
	}
	return curFallback
}

// fallbackRetryFrom is the pending fallback to record before the fallback
// tier becomes target, or "" when a rollout of target would move nothing
// pinned to from: it moves chats on from unless from is the default model,
// and task primaries unless it is the task model (applyFallbackToPlan).
func fallbackRetryFrom(from, target string, t tierShift) string {
	if from == "" || target == "" || from == target || (from == t.effDefault && t.effDefault == t.effTask) {
		return ""
	}
	return from
}

// stagedFallbackRetryFrom is fallbackRetryFrom for a change that moves
// nothing now (--rollout=false). The chats or task primaries still on a
// default or task tier that same change moves away from wait for that tier's
// rollout, and one marker cannot say "tasks only" or "chats only", so such a
// tier is not recorded: a later fallback rollout must not take them.
func stagedFallbackRetryFrom(from, target string, t tierShift) string {
	if (from == t.curDefault && t.curDefault != t.effDefault) || (from == t.curTask && t.curTask != t.effTask) {
		return ""
	}
	return fallbackRetryFrom(from, target, t)
}

func computeWorkspaceTierActions(curDefault, curTask string, taskFollowedDefault bool, wantChat, wantTask, wantFallback *string) []tierAction {
	var actions []tierAction
	newDefault := curDefault
	if wantChat != nil {
		newDefault = *wantChat
		actions = append(actions, tierAction{key: "default_model", set: true, value: newDefault})
	}
	envTask := strings.TrimSpace(envOrFile("FLEET_TASK_MODEL"))
	switch {
	case wantTask != nil:
		if *wantTask == newDefault && envTask == "" {
			actions = append(actions, tierAction{key: "task_model", set: false})
		} else {
			actions = append(actions, tierAction{key: "task_model", set: true, value: *wantTask})
		}
	case wantChat != nil && taskFollowedDefault && curTask != newDefault:
		// Operator changed ONLY the chat model (--chat-model or --tasks=false)
		// while task_model was implicitly following default_model: pin task_model
		// to curTask so newly created tasks keep their current tier without
		// overriding an explicit FLEET_TASK_MODEL env var or existing setting.
		actions = append(actions, tierAction{key: "task_model", set: true, value: curTask})
	}
	if wantFallback != nil && *wantFallback != "" {
		actions = append(actions, tierAction{key: "advanced_model", set: true, value: *wantFallback})
	}
	return actions
}

func applyFallbackToPlan(plan *modelRolloutPlan, curDefault, curTask, curFallback string, opts modelRolloutOptions, fb string, errW io.Writer) {
	if opts.setWorkspaceTiers && configuredTaskFallbackEnv() != "" {
		// In workspace-tier mode (`fleet model set`), FLEET_TASK_FALLBACK_MODEL
		// explicitly owns scheduled-task fallbacks, so changing advanced_model
		// must not overwrite task fallback_model (matching PUT /admin/settings/advanced_model).
		if opts.tasks && !opts.asJSON && errW != nil {
			fmt.Fprintln(errW, "note: FLEET_TASK_FALLBACK_MODEL is set; leaving scheduled task fallback_model unchanged (use 'fleet model rollout --fallback-model ...' to override existing task rows)")
		}
		if fb != "" && curFallback != "" && curFallback != fb && curFallback != curDefault && opts.fromModel == "" {
			if opts.tasks && plan.taskRollout.Model == nil && curFallback != curTask {
				plan.taskRollout.Model = &fb
				plan.taskRollout.FromModel = curFallback
				plan.runTasks = true
			}
			if opts.chats && plan.chatTarget == "" {
				plan.chatTarget = fb
				plan.chatFrom = curFallback
			}
		}
		return
	}
	if opts.tasks {
		plan.taskRollout.FallbackModel = &fb
		if opts.setWorkspaceTiers {
			plan.taskRollout.OnlySetFallbacks = true
		}
		plan.runTasks = true
		if fb != "" && plan.taskRollout.Model == nil && curFallback != "" && curFallback != fb && curFallback != curTask && opts.fromModel == "" {
			plan.taskRollout.Model = &fb
			plan.taskRollout.FromModel = curFallback
		}
	}
	if opts.chats && fb != "" && plan.chatTarget == "" && curFallback != "" && curFallback != fb && curFallback != curDefault && opts.fromModel == "" {
		plan.chatTarget = fb
		plan.chatFrom = curFallback
	}
}

func effectivePostTierModels(curDefault, curFallback string, actions []tierAction) (effDefault, effFallback string) {
	effDefault, effFallback = curDefault, curFallback
	for _, a := range actions {
		if !a.set {
			continue
		}
		switch a.key {
		case "default_model":
			effDefault = a.value
		case "advanced_model":
			effFallback = a.value
		}
	}
	return effDefault, effFallback
}

func resolveRolloutLockdown(ctx context.Context, effDefault, effFallback string, errW io.Writer, chatTarget string, opts modelRolloutOptions) bool {
	if chatTarget == "" {
		return true
	}
	var includeLockdown bool
	if raw := strings.TrimSpace(envOrFile("FLEET_LOCKDOWN_ALLOWED_MODELS")); raw != "" {
		includeLockdown = chatLockdownAllowsModel(ctx, nil, chatTarget)
	} else {
		includeLockdown = config.ModelAllowed(chatTarget, []string{effDefault, effFallback})
	}
	if !includeLockdown && !opts.asJSON {
		fmt.Fprintf(errW, "note: %s is not in the lockdown allow-list; excluding lockdown conversations\n", chatTarget)
	}
	return includeLockdown
}

func previewModelRollout(ctx context.Context, chatSt modelRolloutChatStore, taskSt modelRolloutTaskStore, outW, errW io.Writer, plan modelRolloutPlan, opts modelRolloutOptions) int {
	var jout modelRolloutJSONOutput
	jout.DryRun = true
	populateJSONTierActions(&jout, plan)

	if plan.chatTarget != "" && chatSt != nil {
		convs, err := chatSt.ListConversationsForModelUpdate(ctx, plan.chatFrom, plan.includeLockdown)
		if err != nil {
			fmt.Fprintf(errW, "list conversations: %v\n", err)
			return 5
		}
		jout.ChatsMatched = len(convs)
		for _, c := range convs {
			if strings.TrimSpace(c.Model) == plan.chatTarget {
				continue
			}
			jout.ChatsUpdated++
			if opts.notify && c.HasMessages {
				jout.ChatsNotified++
			}
			if !opts.asJSON {
				cur := c.Model
				if cur == "" {
					cur = "<none>"
				}
				fmt.Fprintf(outW, "chat\t%s\t%s\tmodel %s → %s\n", c.ID, c.UserEmail, cur, plan.chatTarget)
			}
		}
	}
	if plan.runTasks && taskSt != nil {
		taskRes, err := taskSt.RolloutTaskModels(ctx, plan.taskRollout, true)
		if err != nil {
			fmt.Fprintf(errW, "list tasks for rollout: %v\n", err)
			return 5
		}
		jout.TasksScanned = taskRes.ScannedCount
		jout.TasksUpdated = taskRes.UpdatedCount
		jout.TasksPrimaryUpdated = taskRes.PrimaryUpdatedCount
		jout.TasksFallbackUpdated = taskRes.FallbackUpdatedCount
		jout.RecurringTasksUpdated = taskRes.RecurringUpdatedCount
		if !opts.asJSON {
			for _, t := range taskRes.Tasks {
				nextM, nextFB, _, _ := plan.taskRollout.ApplyToPointers(t.Model, t.FallbackModel)
				fmt.Fprintf(outW, "task\t%s\t%s\tmodel %s → %s\tfallback %s → %s\n",
					t.ID, taskLabel(t), optModelStr(t.Model), optModelStr(nextM), optModelStr(t.FallbackModel), optModelStr(nextFB))
			}
		}
	}
	if opts.asJSON {
		emitRolloutJSON(outW, jout)
		return 0
	}
	fmt.Fprintf(errW, "dry-run: %s (%d notified) and %s (%d recurring) would be updated\n",
		plural.Count(jout.ChatsUpdated, "chat", "chats"), jout.ChatsNotified, plural.Count(jout.TasksUpdated, "task", "tasks"), jout.RecurringTasksUpdated)
	return 0
}

func populateJSONTierActions(jout *modelRolloutJSONOutput, plan modelRolloutPlan) {
	jout.ChatTargetModel = plan.chatTarget
	if plan.chatTarget != "" {
		inc := plan.includeLockdown
		jout.LockdownIncluded = &inc
	}
	if plan.taskRollout.Model != nil {
		jout.TaskTargetModel = *plan.taskRollout.Model
	}
	if plan.taskRollout.FallbackModel != nil {
		v := *plan.taskRollout.FallbackModel
		jout.TaskTargetFallback = &v
	}
	for _, a := range plan.tierActions {
		if a.set {
			if jout.WorkspaceTiersUpdated == nil {
				jout.WorkspaceTiersUpdated = map[string]string{}
			}
			jout.WorkspaceTiersUpdated[a.key] = a.value
		} else {
			jout.WorkspaceTiersCleared = append(jout.WorkspaceTiersCleared, a.key)
		}
	}
}

func emitRolloutJSON(outW io.Writer, jout modelRolloutJSONOutput) {
	enc := json.NewEncoder(outW)
	enc.SetIndent("", "  ")
	_ = enc.Encode(jout)
}

// applyWorkspaceTierActions writes the tier actions and reloads the running
// server. On failure, restored reports whether workspace_settings holds the
// tiers it found again (nothing written, or every write undone).
func applyWorkspaceTierActions(ctx context.Context, chatSt modelRolloutChatStore, errW io.Writer, actions []tierAction, serverAddr, adminKeyFlag string, offline bool) (code int, restored bool) {
	if len(actions) == 0 {
		return 0, false
	}
	ws, ok := chatSt.(modelRolloutWorkspaceStore)
	if !ok {
		fmt.Fprintln(errW, "chat store does not support workspace_settings writes")
		return 5, true
	}
	prev, err := ws.WorkspaceSettings(ctx)
	if err != nil {
		fmt.Fprintf(errW, "read workspace_settings: %v\n", err)
		return 5, true
	}
	var touched []string
	for _, a := range actions {
		var werr error
		if a.set {
			_, werr = ws.SetWorkspaceSetting(ctx, a.key, a.value, "cli")
		} else {
			werr = ws.DeleteWorkspaceSetting(ctx, a.key)
		}
		if werr != nil {
			if rerr := restoreWorkspaceSettings(ctx, ws, prev, touched); rerr != nil {
				fmt.Fprintf(errW, "save workspace %s: %v (rollback also failed: %v)\n", a.key, werr, rerr)
				return 5, false
			}
			fmt.Fprintf(errW, "save workspace %s: %v\n", a.key, werr)
			return 5, true
		}
		touched = append(touched, a.key)
	}
	if offline {
		return 0, false
	}
	adminKey := resolveAdminKey(adminKeyFlag)
	if err := notifyRunningServerConfigReload(ctx, serverAddr, adminKey); err != nil {
		return 5, rollbackLiveTierReload(ctx, ws, prev, touched, serverAddr, adminKey, err, errW)
	}
	return 0, false
}

func rollbackLiveTierReload(
	ctx context.Context,
	ws modelRolloutWorkspaceStore,
	prev map[string]store.WorkspaceSetting,
	keys []string,
	serverAddr, adminKey string,
	reloadErr error,
	errW io.Writer,
) (restored bool) {
	if rerr := restoreWorkspaceSettings(ctx, ws, prev, keys); rerr != nil {
		fmt.Fprintf(errW, "apply workspace tiers on running server failed: %v (also failed to restore workspace_settings: %v)\n", reloadErr, rerr)
		return false
	}
	if reapplyErr := notifyRunningServerConfigReload(ctx, serverAddr, adminKey); reapplyErr != nil {
		fmt.Fprintf(errW, "apply workspace tiers on running server failed: %v (rolled back workspace_settings in DB, but re-applying restored tiers on server failed: %v; pass --offline if fleet serve is stopped)\n", reloadErr, reapplyErr)
		return true
	}
	fmt.Fprintf(errW, "apply workspace tiers on running server failed: %v (rolled back workspace_settings and re-applied previous tiers on server)\n", reloadErr)
	return true
}

func restoreWorkspaceSettings(ctx context.Context, ws modelRolloutWorkspaceStore, prev map[string]store.WorkspaceSetting, keys []string) error {
	var errs []error
	for _, k := range keys {
		if old, had := prev[k]; had {
			if _, err := ws.SetWorkspaceSetting(ctx, k, old.Value, old.UpdatedBy); err != nil {
				errs = append(errs, err)
			}
		} else {
			if err := ws.DeleteWorkspaceSetting(ctx, k); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

func notifyRunningServerConfigReload(ctx context.Context, addrFlag, adminKey string) error {
	url := resolveOrchestratorURL(addrFlag) + "/admin/reload-config"
	rctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(rctx, http.MethodPost, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-API-Key", adminKey)
	req.Header.Set("X-Fleet-Reload-Scope", "model_tiers")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(body)))
	}
	return nil
}

func rolloutPromptSummary(plan modelRolloutPlan) string {
	var parts []string
	for _, a := range plan.tierActions {
		if a.set {
			parts = append(parts, a.key+"="+a.value)
		} else {
			parts = append(parts, a.key+"=<reset>")
		}
	}
	if plan.chatTarget != "" {
		parts = append(parts, "chats→"+plan.chatTarget)
	}
	if plan.taskRollout.Model != nil {
		parts = append(parts, "task-model→"+*plan.taskRollout.Model)
	}
	if plan.taskRollout.FallbackModel != nil {
		if *plan.taskRollout.FallbackModel == "" {
			parts = append(parts, "task-fallback→<cleared>")
		} else {
			parts = append(parts, "task-fallback→"+*plan.taskRollout.FallbackModel)
		}
	}
	return strings.Join(parts, ", ")
}

type modelRolloutAdvisoryLocker interface {
	AcquireModelRolloutLock(ctx context.Context) (func(), error)
}

func configuredTaskFallbackEnv() string {
	return strings.TrimSpace(envOrFile("FLEET_TASK_FALLBACK_MODEL"))
}

func acquireCLIModelRolloutLock(ctx context.Context, chatSt modelRolloutChatStore, errW io.Writer) (func(), int) {
	locker, ok := chatSt.(modelRolloutAdvisoryLocker)
	if !ok {
		return func() {}, 0
	}
	release, err := locker.AcquireModelRolloutLock(ctx)
	if err != nil {
		fmt.Fprintf(errW, "acquire model rollout lock: %v\n", err)
		return nil, 5
	}
	return release, 0
}

func rolloutPlansEqual(a, b modelRolloutPlan) bool {
	if len(a.tierActions) != len(b.tierActions) {
		return false
	}
	for i := range a.tierActions {
		if a.tierActions[i] != b.tierActions[i] {
			return false
		}
	}
	if a.chatTarget != b.chatTarget || a.chatFrom != b.chatFrom || a.includeLockdown != b.includeLockdown || a.runTasks != b.runTasks ||
		a.pendingFallbackFrom != b.pendingFallbackFrom || a.clearPendingFallback != b.clearPendingFallback {
		return false
	}
	return optModelStr(a.taskRollout.Model) == optModelStr(b.taskRollout.Model) &&
		a.taskRollout.FromModel == b.taskRollout.FromModel &&
		(a.taskRollout.FallbackModel == nil) == (b.taskRollout.FallbackModel == nil) &&
		(a.taskRollout.FallbackModel == nil || *a.taskRollout.FallbackModel == *b.taskRollout.FallbackModel) &&
		a.taskRollout.FromFallbackModel == b.taskRollout.FromFallbackModel &&
		a.taskRollout.OnlySetFallbacks == b.taskRollout.OnlySetFallbacks &&
		a.taskRollout.RecurringOnly == b.taskRollout.RecurringOnly
}

func confirmAndLockRolloutPlan(
	ctx context.Context,
	chatSt modelRolloutChatStore,
	errW io.Writer,
	noConfirm bool,
	confirm func(bool, string) int,
	resolve func() (modelRolloutPlan, int),
) (modelRolloutPlan, func(), int) {
	initialPlan, code := resolve()
	if code != 0 {
		return modelRolloutPlan{}, nil, code
	}
	prompt := fmt.Sprintf("Apply model update (%s)?", rolloutPromptSummary(initialPlan))
	if code := confirm(noConfirm, prompt); code != 0 {
		return modelRolloutPlan{}, nil, code
	}

	release, code := acquireCLIModelRolloutLock(ctx, chatSt, errW)
	if code != 0 {
		return modelRolloutPlan{}, nil, code
	}
	plan, code := resolve()
	if code != 0 {
		release()
		return modelRolloutPlan{}, nil, code
	}
	if noConfirm || rolloutPlansEqual(initialPlan, plan) {
		return plan, release, 0
	}

	// Another operator mutated workspace_settings while waiting on interactive
	// confirmation: release the lock before reading stdin again, ask the
	// operator to confirm the updated plan, and verify once more under the lock.
	release()
	fmt.Fprintln(errW, "note: workspace model tiers changed while waiting for confirmation")
	prompt2 := fmt.Sprintf("Apply updated model plan (%s)?", rolloutPromptSummary(plan))
	if code := confirm(false, prompt2); code != 0 {
		return modelRolloutPlan{}, nil, code
	}
	release2, code := acquireCLIModelRolloutLock(ctx, chatSt, errW)
	if code != 0 {
		return modelRolloutPlan{}, nil, code
	}
	plan2, code := resolve()
	if code != 0 {
		release2()
		return modelRolloutPlan{}, nil, code
	}
	if !rolloutPlansEqual(plan, plan2) {
		release2()
		fmt.Fprintln(errW, "workspace model tiers changed again during confirmation; re-run command")
		return modelRolloutPlan{}, nil, 5
	}
	return plan2, release2, 0
}

func runModelRollout(
	ctx context.Context,
	chatSt modelRolloutChatStore,
	taskSt modelRolloutTaskStore,
	outW, errW io.Writer,
	opts modelRolloutOptions,
) int {
	opts.normalizeDefaults()
	if opts.dryRun {
		plan, code := resolveModelRolloutPlan(ctx, chatSt, errW, opts)
		if code != 0 {
			return code
		}
		return previewModelRollout(ctx, chatSt, taskSt, outW, errW, plan, opts)
	}

	plan, release, code := confirmAndLockRolloutPlan(ctx, chatSt, errW, opts.noConfirm, confirmBulkMutation, func() (modelRolloutPlan, int) {
		return resolveModelRolloutPlan(ctx, chatSt, errW, opts)
	})
	if code != 0 {
		return code
	}
	defer release()
	return executeLockedModelRolloutPlan(ctx, chatSt, taskSt, outW, errW, plan, opts)
}

func executeLockedModelRolloutPlan(
	ctx context.Context,
	chatSt modelRolloutChatStore,
	taskSt modelRolloutTaskStore,
	outW, errW io.Writer,
	plan modelRolloutPlan,
	opts modelRolloutOptions,
) int {
	var prevPending string
	if plan.pendingFallbackFrom != "" {
		var err error
		if prevPending, err = loadCLIPendingFallback(ctx, chatSt); err != nil {
			fmt.Fprintf(errW, "read pending fallback rollout state: %v\n", err)
			return 5
		}
		if err := saveCLIPendingFallback(ctx, chatSt, plan.pendingFallbackFrom); err != nil {
			fmt.Fprintf(errW, "save pending fallback rollout state: %v\n", err)
			return 5
		}
	}
	tiersCommitted := false
	if len(plan.tierActions) > 0 {
		code, restored := applyWorkspaceTierActions(ctx, chatSt, errW, plan.tierActions, opts.serverAddr, opts.adminKey, opts.offline)
		if code != 0 {
			// The marker names the fallback this tier change replaces; once the
			// change is undone it must name the earlier one again.
			if restored && plan.pendingFallbackFrom != "" {
				if err := saveCLIPendingFallback(ctx, chatSt, prevPending); err != nil {
					fmt.Fprintf(errW, "restore pending fallback rollout state: %v\n", err)
				}
			}
			return code
		}
		tiersCommitted = true
	}

	// Execute task rollout BEFORE chat rollout so a scheduler failure aborts
	// before conversations are updated or chat upgrade notices are inserted.
	var taskRes models.TaskModelRolloutResult
	if plan.runTasks && taskSt != nil {
		var err error
		taskRes, err = taskSt.RolloutTaskModels(ctx, plan.taskRollout, false)
		if err != nil {
			if tiersCommitted {
				partialMsg := fmt.Sprintf("rollout tasks: %v (%s updated before task rollout failed; re-run the same command once resolved)", err, plural.Count(len(plan.tierActions), "workspace model tier", "workspace model tiers"))
				emitPartialRolloutFailure(outW, errW, opts.asJSON, plan, taskRes, partialMsg)
				return 5
			}
			fmt.Fprintf(errW, "rollout tasks: %v\n", err)
			return 5
		}
	}

	var chatRes store.ConversationModelRolloutResult
	if plan.chatTarget != "" && chatSt != nil {
		var err error
		chatRes, err = chatSt.RolloutConversationModel(ctx, plan.chatTarget, plan.chatFrom, plan.includeLockdown, opts.notify)
		if err != nil {
			if tiersCommitted || taskRes.UpdatedCount > 0 {
				tiers := 0
				if tiersCommitted {
					tiers = len(plan.tierActions)
				}
				partialMsg := formatChatRolloutPartialError(err, tiers, taskRes.UpdatedCount)
				emitPartialRolloutFailure(outW, errW, opts.asJSON, plan, taskRes, partialMsg)
				return 5
			}
			fmt.Fprintf(errW, "rollout conversations: %v\n", err)
			return 5
		}
	}

	if plan.clearPendingFallback {
		if err := saveCLIPendingFallback(ctx, chatSt, ""); err != nil {
			if tiersCommitted || taskRes.UpdatedCount > 0 || chatRes.UpdatedCount > 0 {
				partialMsg := fmt.Sprintf("clear pending fallback rollout state: %v (rollout updates committed; re-run the same command once resolved)", err)
				emitPartialRolloutFailureWithChats(outW, errW, opts.asJSON, plan, taskRes, chatRes, partialMsg)
				return 5
			}
			fmt.Fprintf(errW, "clear pending fallback rollout state: %v\n", err)
			return 5
		}
	}

	if opts.asJSON {
		var jout modelRolloutJSONOutput
		populateJSONTierActions(&jout, plan)
		jout.ChatsMatched = chatRes.MatchedCount
		jout.ChatsUpdated = chatRes.UpdatedCount
		jout.ChatsNotified = chatRes.NotifiedCount
		jout.TasksScanned = taskRes.ScannedCount
		jout.TasksUpdated = taskRes.UpdatedCount
		jout.TasksPrimaryUpdated = taskRes.PrimaryUpdatedCount
		jout.TasksFallbackUpdated = taskRes.FallbackUpdatedCount
		jout.RecurringTasksUpdated = taskRes.RecurringUpdatedCount
		emitRolloutJSON(outW, jout)
		return 0
	}

	fmt.Fprintf(errW, "rolled out models: %s updated (%d notified), %s updated (%d recurring)\n",
		plural.Count(chatRes.UpdatedCount, "chat", "chats"), chatRes.NotifiedCount, plural.Count(taskRes.UpdatedCount, "task", "tasks"), taskRes.RecurringUpdatedCount)
	return 0
}

func emitPartialRolloutFailure(
	outW, errW io.Writer,
	asJSON bool,
	plan modelRolloutPlan,
	taskRes models.TaskModelRolloutResult,
	partialMsg string,
) {
	emitPartialRolloutFailureWithChats(outW, errW, asJSON, plan, taskRes, store.ConversationModelRolloutResult{}, partialMsg)
}

func emitPartialRolloutFailureWithChats(
	outW, errW io.Writer,
	asJSON bool,
	plan modelRolloutPlan,
	taskRes models.TaskModelRolloutResult,
	chatRes store.ConversationModelRolloutResult,
	partialMsg string,
) {
	if asJSON {
		var jout modelRolloutJSONOutput
		populateJSONTierActions(&jout, plan)
		jout.ChatsMatched = chatRes.MatchedCount
		jout.ChatsUpdated = chatRes.UpdatedCount
		jout.ChatsNotified = chatRes.NotifiedCount
		jout.TasksScanned = taskRes.ScannedCount
		jout.TasksUpdated = taskRes.UpdatedCount
		jout.TasksPrimaryUpdated = taskRes.PrimaryUpdatedCount
		jout.TasksFallbackUpdated = taskRes.FallbackUpdatedCount
		jout.RecurringTasksUpdated = taskRes.RecurringUpdatedCount
		jout.PartialError = partialMsg
		emitRolloutJSON(outW, jout)
	}
	fmt.Fprintln(errW, partialMsg)
}

// formatChatRolloutPartialError says what the rollout changed before the chat
// phase failed: tiers is how many workspace model tiers it committed (0 for
// none), tasksUpdated how many tasks.
func formatChatRolloutPartialError(err error, tiers, tasksUpdated int) string {
	tierText := plural.Count(tiers, "workspace model tier", "workspace model tiers")
	taskText := plural.Count(tasksUpdated, "task", "tasks")
	switch {
	case tiers > 0 && tasksUpdated > 0:
		return fmt.Sprintf("rollout conversations: %v (%s and %s updated before chat rollout failed)", err, tierText, taskText)
	case tiers > 0:
		return fmt.Sprintf("rollout conversations: %v (%s updated before chat rollout failed)", err, tierText)
	default:
		return fmt.Sprintf("rollout conversations: %v (%s updated before chat rollout failed)", err, taskText)
	}
}

func modelResetCmd(argv []string) int {
	fs := flag.NewFlagSet("model reset", flag.ContinueOnError)
	dbURL := fs.String("database-url", "", "Postgres DSN (default: DATABASE_URL)")
	tier := fs.String("tier", "all", "tier to reset: all, default (chats), task (tasks), or fallback")
	rollout := fs.Bool("rollout", true, "also sync existing chats/tasks to the reverted effective tiers")
	notify := fs.Bool("notify", true, "insert a UI-only model upgrade notice into active chats whose model changes")
	serverAddr := fs.String("server", "", "orchestrator address for live tier reload (default FLEET_ORCHESTRATOR_ADDR or 127.0.0.1:8000)")
	adminKey := fs.String("admin-key", "", "admin API key for live tier reload (default ADMIN_API_KEY env or fleet.env)")
	offline := fs.Bool("offline", false, "reset workspace_settings without notifying a running server (use only when fleet serve is stopped)")
	dryRun := fs.Bool("dry-run", false, "preview changes without writing")
	noConfirm := fs.Bool("no-confirm", false, "skip interactive confirmation")
	yes := fs.Bool("yes", false, "skip interactive confirmation (alias for --no-confirm)")
	shortYes := fs.Bool("y", false, "skip interactive confirmation (shorthand for --yes)")
	asJSON := fs.Bool("json", false, "emit structured JSON result on stdout")
	if err := fs.Parse(argv); err != nil {
		return 1
	}
	if fs.NArg() > 0 {
		return errf(1, "unexpected positional argument %q", fs.Arg(0))
	}

	dsn, err := chatDSN(*dbURL)
	if err != nil {
		return errf(1, "%v", err)
	}
	chatSt, err := openChatStoreDSN(dsn)
	if err != nil {
		return errf(1, "open chat DB: %v", err)
	}
	defer chatSt.Close()

	schedSt, code := openSchedStorage(*dbURL)
	if schedSt == nil {
		return code
	}
	defer schedSt.Close()

	return runModelReset(context.Background(), chatSt, schedSt, os.Stdout, os.Stderr, modelResetOptions{
		tier:       *tier,
		rollout:    *rollout,
		notify:     *notify,
		serverAddr: *serverAddr,
		adminKey:   *adminKey,
		offline:    *offline,
		dryRun:     *dryRun,
		noConfirm:  *noConfirm || *yes || *shortYes,
		asJSON:     *asJSON,
	})
}

type modelResetOptions struct {
	tier       string
	rollout    bool
	notify     bool
	serverAddr string
	adminKey   string
	offline    bool
	dryRun     bool
	noConfirm  bool
	asJSON     bool
}

func resetKeysForTier(raw string) ([]string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "all":
		return []string{"default_model", "task_model", "advanced_model"}, nil
	case "default", "chat", "chats", "default_model":
		return []string{"default_model"}, nil
	case "task", "tasks", "task_model":
		return []string{"task_model"}, nil
	case "fallback", "advanced", "advanced_model":
		return []string{"advanced_model"}, nil
	default:
		return nil, fmt.Errorf("unknown --tier %q (want all, default, task, or fallback)", raw)
	}
}

func buildResetRolloutPlan(ctx context.Context, chatSt modelRolloutChatStore, errW io.Writer, keys []string, ropts modelRolloutOptions) (modelRolloutPlan, int) {
	curDef, curTask, curFB, err := resolveEffectiveBoxTiers(ctx, chatSt)
	if err != nil {
		fmt.Fprintf(errW, "read workspace_settings: %v\n", err)
		return modelRolloutPlan{}, 5
	}
	pendingFB, err := loadCLIPendingFallback(ctx, chatSt)
	if err != nil {
		fmt.Fprintf(errW, "read pending fallback rollout state: %v\n", err)
		return modelRolloutPlan{}, 5
	}
	ignore := make(map[string]bool, len(keys))
	var actions []tierAction
	for _, k := range keys {
		ignore[k] = true
		actions = append(actions, tierAction{key: k, set: false})
	}
	nextDef, nextTask, nextFB, err := resolveBoxTierDetails(ctx, chatSt, ignore)
	if err != nil {
		fmt.Fprintf(errW, "read workspace_settings: %v\n", err)
		return modelRolloutPlan{}, 5
	}
	plan := modelRolloutPlan{tierActions: actions}
	tiers := tierShift{curDefault: curDef, effDefault: nextDef.Value, curTask: curTask, effTask: nextTask.Value}
	if ropts.rollout {
		populateResetRolloutPlan(&plan, ignore, tiers, curFB, pendingFB, nextDef, nextTask, nextFB)
	} else if ignore["advanced_model"] {
		// As with 'fleet model set --rollout=false': record the fallback that
		// chats and task primaries stay on so a later rollout still moves them.
		fromFB := outgoingFallback(curFB, pendingFB, nextFB.Value, tiers)
		plan.pendingFallbackFrom = stagedFallbackRetryFrom(fromFB, nextFB.Value, tiers)
	}
	if code := validatePlanSlugs(errW, plan); code != 0 {
		return modelRolloutPlan{}, code
	}
	plan.includeLockdown = resolveRolloutLockdown(ctx, nextDef.Value, nextFB.Value, errW, plan.chatTarget, ropts)
	return plan, 0
}

func runModelReset(ctx context.Context, chatSt modelRolloutChatStore, taskSt modelRolloutTaskStore, outW, errW io.Writer, opts modelResetOptions) int {
	keys, err := resetKeysForTier(opts.tier)
	if err != nil {
		fmt.Fprintln(errW, err)
		return 1
	}
	if !opts.dryRun && !opts.offline && resolveAdminKey(opts.adminKey) == "" {
		fmt.Fprintf(errW, "admin key required for live tier reload: pass --admin-key, set ADMIN_API_KEY (in the shell or in %s), or pass --offline if fleet serve is stopped\n", serverEnvFile(""))
		return 1
	}
	ropts := modelRolloutOptions{
		chats:      true,
		tasks:      true,
		rollout:    opts.rollout,
		notify:     opts.notify,
		serverAddr: opts.serverAddr,
		adminKey:   opts.adminKey,
		offline:    opts.offline,
		dryRun:     opts.dryRun,
		noConfirm:  opts.noConfirm,
		asJSON:     opts.asJSON,
	}
	if opts.dryRun {
		plan, code := buildResetRolloutPlan(ctx, chatSt, errW, keys, ropts)
		if code != 0 {
			return code
		}
		return previewModelRollout(ctx, chatSt, taskSt, outW, errW, plan, ropts)
	}
	plan, release, code := confirmAndLockRolloutPlan(ctx, chatSt, errW, opts.noConfirm, confirmBulkMutation, func() (modelRolloutPlan, int) {
		return buildResetRolloutPlan(ctx, chatSt, errW, keys, ropts)
	})
	if code != 0 {
		return code
	}
	defer release()
	return executeLockedModelRolloutPlan(ctx, chatSt, taskSt, outW, errW, plan, ropts)
}

func populateResetRolloutPlan(plan *modelRolloutPlan, resetKeys map[string]bool, tiers tierShift, curFB, pendingFB string, nextDef, nextTask, nextFB tierInfo) {
	if resetKeys["default_model"] {
		plan.chatTarget = nextDef.Value
		plan.clearPendingFallback = true
		if nextTask.Source == "follows_default" || resetKeys["task_model"] {
			v := nextTask.Value
			plan.taskRollout.Model = &v
			plan.runTasks = true
		}
	}
	if resetKeys["task_model"] && plan.taskRollout.Model == nil {
		v := nextTask.Value
		plan.taskRollout.Model = &v
		plan.runTasks = true
	}
	if resetKeys["advanced_model"] {
		fromFB := outgoingFallback(curFB, pendingFB, nextFB.Value, tiers)
		ropts := modelRolloutOptions{chats: true, tasks: true, setWorkspaceTiers: true}
		applyFallbackToPlan(plan, nextDef.Value, tiers.curTask, fromFB, ropts, nextFB.Value, nil)
		plan.pendingFallbackFrom = fallbackRetryFrom(fromFB, nextFB.Value, tiers)
		plan.clearPendingFallback = true
	}
}
