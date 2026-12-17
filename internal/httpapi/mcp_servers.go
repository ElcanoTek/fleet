// MCP-server catalog surfaces: the startup Optional-server catalog
// (GET /mcp-servers), the opt-in whitelist shared with the chat path, and the
// per-conversation Tools-picker routes (GET/POST
// /conversations/{id}/mcp-servers). Split out of server.go (#1127). The
// trust-labeled directory endpoint lives in mcp_catalog.go.

package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/ElcanoTek/fleet/internal/agent"
	"github.com/ElcanoTek/fleet/internal/agentcore"
	"github.com/ElcanoTek/fleet/internal/clientconfig"
	"github.com/ElcanoTek/fleet/internal/logging"
	"github.com/ElcanoTek/fleet/internal/mcpoauth"
	"github.com/ElcanoTek/fleet/internal/pgtext"
	"github.com/ElcanoTek/fleet/internal/safe"
	"github.com/ElcanoTek/fleet/internal/store"
)

// ── /mcp-servers ───────────────────────────────────────────────────────────

// listMCPServerCatalog returns Optional controls plus locked always-on status
// without any per-conversation opt-in state. The frontend calls this on startup
// so the Tools picker can render for brand-new chats. For Optional rows,
// `enabled` reflects EnabledByDefault; for always-on rows it reflects live
// discovery availability. Per-conversation state later overrides only the
// Optional seed.
func (s *Server) listMCPServerCatalog(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	catalog := s.agent.MCPServerCatalog()
	// Availability layer (unified connector UX): the user's connections-page
	// prefs decide which bundled connectors this pre-conversation picker offers
	// and which start enabled. Best-effort — a prefs read failure falls back to
	// operator defaults.
	prefs, perr := s.store.ListConnectorPrefs(r.Context(), userFromCtx(r.Context()))
	if perr != nil {
		prefs = nil
	}
	// Always-on bundle servers are status rows, not opt-ins. Keep them in the
	// same response so chat can report the actual live discovery state beside
	// the optional controls without ever persisting them as conversation
	// choices.
	cats := s.connectorCategories()
	servers := s.alwaysOnMCPServerCatalogEntries()
	for _, info := range catalog {
		avail, defaultOn, seat := bundledPrefFor(prefs, info)
		if !avail {
			continue
		}
		servers = append(servers, map[string]any{
			"name":         info.Name,
			"display_name": info.DisplayName,
			"description":  info.Description,
			"tools":        info.Tools,
			"tool_count":   info.ToolCount,
			"enabled":      defaultOn,
			"beta":         info.Beta,
			// Separate group so adding this longer key doesn't re-align
			// the block above.
			"enabled_by_default": info.EnabledByDefault,
			// Manifest-declared external data this connector touches.
			"data_sources": info.DataSources,
			// Provisioned credential-account seat names (never secret values).
			"accounts": info.Accounts,
			// The user's Settings > Connections default seat ("" = the
			// deployment's own), so the picker names what "default" means.
			"default_account": seat,
			"category":        categoryFor(cats, info.Name),
			"status":          optionalConnectorStatus(info),
		})
	}
	servers = append(servers, s.needsSetupCatalogEntries(servers)...)
	// Per-user remote (hosted) MCP servers (#443): merge the caller's connected
	// servers into the Optional-server catalog so they show up in the Tools picker
	// as toggleable, default-on entries (gated per conversation like a bundle
	// Optional server). Best-effort — a lookup error never breaks the catalog.
	if s.remoteMCP != nil && s.remoteMCP.Enabled() {
		user := userFromCtx(r.Context())
		if conns, err := s.remoteMCP.ConnectedServersForUser(r.Context(), user); err == nil {
			bundledNames := s.bundledConnectorNames()
			catalog := s.effectiveRemoteCatalog(r.Context())
			for _, g := range agent.GroupRemoteMCPSeats(conns) {
				if bundledNames[strings.ToLower(strings.TrimSpace(g.Name))] {
					continue
				}
				servers = append(servers, s.remoteCatalogEntry(g, true, "", catalog))
			}
		} else {
			logging.From(r.Context()).Error("mcp catalog: remote server lookup failed", "user", user, "err", err)
		}
	}
	// What a chat turn can call: interactive_hidden_tools are not offered
	// (mcp_servers_hidden.go).
	servers = hideInteractiveHiddenTools(servers)
	writeJSON(w, r, s.withAccountGroups(r.Context(), map[string]any{"servers": servers, "categories": s.clientConfig.ConnectorCategories()}, servers, nil))
}

// defaultEnabledOptionalMCPServers returns the canonical (lowercased, sorted,
// deduplicated) optional MCP server seed for a brand-new conversation created
// outside the pre-chat composer (e.g. POST /conversations from Settings →
// Personas "Start patrol" or Orchestrator "Discuss this run"): the bundled
// optional connectors that are available and default-on under the caller's
// connector preferences, plus the caller's connected remote MCP servers.
// Mirrors the `enabled && !always_on` seed that listMCPServerCatalog hands the
// pre-chat Tools picker.
func (s *Server) defaultEnabledOptionalMCPServers(ctx context.Context, user string) []string {
	var prefs map[string]store.ConnectorPref
	if s.store != nil && user != "" {
		if list, err := s.store.ListConnectorPrefs(ctx, user); err == nil {
			prefs = list
		}
	}
	var catalog []agent.OptionalServerInfo
	if s.agent != nil {
		catalog = chatVisibleConnectors(s.agent.MCPServerCatalog(), agentcore.InteractiveHiddenTools())
	}
	seen := make(map[string]bool, len(catalog))
	var out []string
	add := func(name string) {
		key := strings.ToLower(strings.TrimSpace(name))
		if key == "" || seen[key] {
			return
		}
		seen[key] = true
		out = append(out, key)
	}
	for _, info := range catalog {
		avail, defaultOn, _ := bundledPrefFor(prefs, info)
		if !avail || !defaultOn {
			continue
		}
		add(info.Name)
	}
	if s.remoteMCP != nil && s.remoteMCP.Enabled() && user != "" {
		if conns, err := s.remoteMCP.ConnectedServersForUser(ctx, user); err == nil {
			bundledNames := s.bundledConnectorNames()
			for _, g := range agent.GroupRemoteMCPSeats(conns) {
				if bundledNames[strings.ToLower(strings.TrimSpace(g.Name))] {
					continue
				}
				add(g.Name)
			}
		} else {
			logging.From(ctx).Error("mcp defaults: remote server lookup failed", "user", safe.LogSafe(user), "err", err)
		}
	}
	sort.Strings(out)
	return out
}

// Connection statuses for the Tools picker. "available" connectors get a
// switch (or the always-on lock); the other two never do. "needs_setup" is a
// manifest connector whose credentials are not set on this box, so it never
// launched; "unavailable" launched (or was meant to) but exposes no tools.
const (
	connectorStatusAvailable   = "available"
	connectorStatusNeedsSetup  = "needs_setup"
	connectorStatusUnavailable = "unavailable"
)

// optionalConnectorStatus is an Optional connector's picker status: a bundled
// server that started but exposed no tools has nothing to turn on. The native
// image-generation entry has no MCP tools by design and is always available.
func optionalConnectorStatus(info agent.OptionalServerInfo) string {
	if info.ToolCount == 0 && info.Name != agent.OptionalNativeImageGenName {
		return connectorStatusUnavailable
	}
	return connectorStatusAvailable
}

// connectorMetaProvider is the Manager's live connector metadata, refreshed by
// an MCP reload. Narrow like alwaysOnMCPServerCatalogProvider so transport
// fakes need not grow it.
type connectorMetaProvider interface {
	ConnectorMeta() []clientconfig.ConnectorMeta
}

// connectorMeta is every manifest connector's picker metadata: the Manager's
// reload-fresh snapshot when it has one, else the boot bundle's.
func (s *Server) connectorMeta() []clientconfig.ConnectorMeta {
	if p, ok := s.agent.(connectorMetaProvider); ok {
		if meta := p.ConnectorMeta(); meta != nil {
			return meta
		}
	}
	if s.clientConfig != nil {
		return s.clientConfig.ConnectorMeta()
	}
	return nil
}

// bundledConnectorNames returns the lowercased names of every connector
// supplied by the bundle (live optional catalog, live always-on catalog, and
// manifest-declared connectors including those awaiting setup).
func (s *Server) bundledConnectorNames() map[string]bool {
	names := map[string]bool{}
	add := func(name string) {
		if key := strings.ToLower(strings.TrimSpace(name)); key != "" {
			names[key] = true
		}
	}
	if s.agent != nil {
		for _, info := range s.agent.MCPServerCatalog() {
			add(info.Name)
		}
		if provider, ok := s.agent.(alwaysOnMCPServerCatalogProvider); ok && provider != nil {
			for _, info := range provider.AlwaysOnMCPServerCatalog() {
				add(info.Name)
			}
		}
	}
	for _, m := range s.connectorMeta() {
		add(m.Name)
	}
	return names
}

// checkRemoteMCPNameCollision refuses a hosted connection whose name collides
// (case-insensitively) with a bundled connector (#2237).
func (s *Server) checkRemoteMCPNameCollision(rawName string) error {
	trimmed := strings.TrimSpace(rawName)
	key := strings.ToLower(trimmed)
	if key == "" {
		return nil
	}
	if s.bundledConnectorNames()[key] {
		return fmt.Errorf("a built-in connector named %q already exists — choose a different name", trimmed)
	}
	return nil
}

// connectorCategories maps each bundled connector to its picker category
// (Misc Tools when untagged; untagged connectors are warned about at
// startup). Built once per request; look names up with categoryFor.
func (s *Server) connectorCategories() map[string]string {
	out := map[string]string{}
	for _, m := range s.connectorMeta() {
		out[m.Name] = m.Category
	}
	return out
}

// categoryFor is a connector's category from connectorCategories, else Misc
// Tools (the native image entry, or a server the bundle does not declare).
func categoryFor(cats map[string]string, name string) string {
	if c, ok := cats[name]; ok {
		return c
	}
	return clientconfig.MiscConnectorCategory
}

// needsSetupCatalogEntries lists the manifest connectors whose credentials
// are not set on this box. They never launched, so they have no switch and no
// opt-in; the picker shows them only in search (and the library always), with
// copy that depends on whether the viewer is an admin. Tool names are the
// manifest allowlist, the only ones known without launching the server.
// listed is the rows already built; a name there is never repeated.
func (s *Server) needsSetupCatalogEntries(listed []map[string]any) []map[string]any {
	seen := make(map[string]bool, len(listed))
	for _, e := range listed {
		if name, _ := e["name"].(string); name != "" {
			seen[name] = true
		}
	}
	var out []map[string]any
	for _, m := range s.connectorMeta() {
		// A connector that is running is configured, whatever the snapshot says.
		if m.Configured || seen[m.Name] {
			continue
		}
		tools := append([]string{}, m.Tools...)
		sort.Strings(tools)
		out = append(out, map[string]any{
			"name":         m.Name,
			"display_name": m.DisplayName,
			"description":  m.Description,
			"tools":        tools,
			"tool_count":   len(tools),
			"enabled":      false,
			"always_on":    !m.Optional,
			"category":     m.Category,
			"status":       connectorStatusNeedsSetup,
		})
	}
	return out
}

// remoteCatalogMatch returns the directory entry a hosted connection was
// added from, matched by endpoint (the entry's URL or one of its regional
// variants, compared as canonical resource URIs). nil when the directory does
// not list the URL — a server the user typed in by hand.
func (s *Server) remoteCatalogMatch(url string) *clientconfig.RemoteMCPCatalogEntry {
	if s.clientConfig == nil {
		return nil
	}
	canon := func(u string) string {
		u = strings.TrimSpace(u)
		if c, err := mcpoauth.CanonicalResourceURI(u); err == nil {
			return c
		}
		return u
	}
	want := canon(url)
	for i := range s.clientConfig.RemoteMCPCatalog {
		e := &s.clientConfig.RemoteMCPCatalog[i]
		match := canon(e.URL) == want
		for _, v := range e.URLVariants {
			match = match || canon(v.URL) == want
		}
		if match {
			return e
		}
	}
	return nil
}

// remoteConnectionCategory groups a hosted connection under the directory
// category of the catalog entry it was added from (matched by endpoint), so
// it shows under the same heading the Connections directory uses. A URL the
// directory does not list, or a slug outside the picker's list, is Misc Tools.
func (s *Server) remoteConnectionCategory(url string) string {
	if e := s.remoteCatalogMatch(url); e != nil {
		return clientconfig.ConnectorCategoryOr(e.Category)
	}
	return clientconfig.MiscConnectorCategory
}

// effectiveRemoteCatalog is the directory as Settings -> Connections serves
// it: the bundle's remote catalog with the box's Microsoft 365 endpoint
// applied, so a connection added from any card can be matched back to it.
func (s *Server) effectiveRemoteCatalog(ctx context.Context) []clientconfig.RemoteMCPCatalogEntry {
	if s.clientConfig == nil {
		return nil
	}
	return applyMS365CatalogOverride(s.clientConfig.RemoteMCPCatalog, s.resolveMS365Config(ctx))
}

// catalogCopyFor is the directory entry's display name and description for a
// hosted connection added from it, so the Tools picker and Settings ->
// Connections show the label and sentence the directory card shows instead of
// the connection's id and a generic line. The join is the one the add flow
// uses (operatorOAuthClientFor): the entry's name — the directory add form
// saves it as the row's — and an endpoint the entry allows, its URL, a
// concrete instantiation of its {placeholder} template, or a listed regional
// variant (catalogEntryMatchesURL). A server the user added by hand under a
// name of their own keeps that name. Empty strings when nothing matches or
// the entry leaves a field blank: the caller keeps its own fallback. A custom
// connector (Connector Studio's http_tools or playwright transport) is the
// user's own work even at a directory endpoint under a directory name, so it
// never takes card copy.
func catalogCopyFor(catalog []clientconfig.RemoteMCPCatalogEntry, transport, name, rawURL string) (displayName, description string) {
	if transport == store.RemoteMCPTransportHTTPTools || transport == store.RemoteMCPTransportPlaywright {
		return "", ""
	}
	canonURL, err := mcpoauth.CanonicalResourceURI(strings.TrimSpace(rawURL))
	if err != nil {
		return "", ""
	}
	for i := range catalog {
		e := catalog[i]
		if strings.TrimSpace(e.Name) != name || !catalogEntryMatchesURL(e, canonURL) {
			continue
		}
		return strings.TrimSpace(e.DisplayName), strings.TrimSpace(e.Description)
	}
	return "", ""
}

// alwaysOnMCPServerCatalogProvider is deliberately narrower than turnEngine.
// Manager implements it, while existing transport fakes do not have to grow a
// method for a read-only UI capability they do not exercise.
type alwaysOnMCPServerCatalogProvider interface {
	AlwaysOnMCPServerCatalog() []agent.AlwaysOnServerInfo
}

// alwaysOnMCPServerCatalogEntries returns locked status rows for chat's Tools
// picker. Available comes from live MCP discovery; a manifest-enabled server
// that exposed no tools is returned unchecked/unavailable rather than being
// painted permanently on. Tool names are intentionally omitted: the public
// status snapshot exposes only the allowlisted count.
func (s *Server) alwaysOnMCPServerCatalogEntries() []map[string]any {
	provider, ok := s.agent.(alwaysOnMCPServerCatalogProvider)
	if !ok {
		return []map[string]any{}
	}
	catalog := provider.AlwaysOnMCPServerCatalog()
	cats := s.connectorCategories()
	hidden := agentcore.InteractiveHiddenTools()
	servers := make([]map[string]any, 0, len(catalog))
	for _, info := range catalog {
		status := connectorStatusAvailable
		if !info.Available {
			status = connectorStatusUnavailable
		}
		// What a chat turn can call (mcp_servers_hidden.go): the tools
		// interactive_hidden_tools keeps out of chat are not counted, and a
		// connector with none left is not listed. Names never leave the server.
		count := info.ToolCount - chatHiddenCount(hidden, info.Name, info.Tools)
		if info.ToolCount > 0 && count <= 0 {
			continue
		}
		servers = append(servers, map[string]any{
			"name":         info.Name,
			"display_name": info.DisplayName,
			"description":  info.Description,
			"tools":        []string{},
			"tool_count":   count,
			"enabled":      info.Available,
			"always_on":    true,
			"category":     categoryFor(cats, info.Name),
			"status":       status,
		})
	}
	return servers
}

// remoteCatalogEntry renders one hosted connection NAME for the Tools picker
// (#988): its labeled seats, the default seat, and — on the per-conversation
// route — this conversation's override. Seats carry labels only, never
// credentials.
func (s *Server) remoteCatalogEntry(g agent.RemoteMCPSeatGroup, enabled bool, account string, catalog []clientconfig.RemoteMCPCatalogEntry) map[string]any {
	desc := "Remote MCP server you connected (" + g.URL + ")."
	display := g.Name
	// catalogCopy marks a label and description that came from the bundle's
	// directory entry, not from the user: the web localizes those through the
	// bundle catalogs like any other connector copy.
	catalogCopy := false
	tools := []string{}
	toolCount := 0
	switch g.Transport {
	case store.RemoteMCPTransportHTTPTools:
		desc = "Custom API connector (" + g.URL + ")."
		if len(g.Tools) > 0 {
			tools = g.Tools
			toolCount = g.ToolCount
		}
	case store.RemoteMCPTransportPlaywright:
		desc = "Browser automation connector (" + g.URL + ")."
		if len(g.Tools) > 0 {
			tools = g.Tools
			toolCount = g.ToolCount
		}
	default:
		// A connection added from the directory reads the way its card does.
		// Custom connectors (above) are synthesized by the user, so they keep
		// their own name and the connector-kind sentence.
		if dn, d := catalogCopyFor(catalog, g.Transport, g.Name, g.URL); dn != "" || d != "" {
			if dn != "" {
				display = dn
			}
			if d != "" {
				desc = d
			}
			catalogCopy = true
		}
	}
	return map[string]any{
		"name":               g.Name,
		"display_name":       display,
		"description":        desc,
		"catalog_copy":       catalogCopy,
		"tools":              tools,
		"tool_count":         toolCount,
		"enabled":            enabled,
		"beta":               false,
		"enabled_by_default": true,
		"accounts":           g.Accounts,
		"default_account":    g.DefaultAccount,
		"account":            account,
		"remote":             true,
		"category":           s.remoteConnectionCategory(g.URL),
		"status":             connectorStatusAvailable,
	}
}

// remoteSeatCatalog is the seat universe a conversation may pin for hosted
// connections: every seat the user owns or was shared, regardless of status
// or prefs — mirroring optionalServerWhitelist, a needs_reauth seat must stay
// pinnable so a full-set POST during re-authorization does not silently drop
// the pin. Keyed by lowercased connection name → set of labels (plus "" for
// an unlabeled seat).
func (s *Server) remoteSeatCatalog(ctx context.Context, user string) map[string]map[string]bool {
	out := map[string]map[string]bool{}
	if s.remoteMCP == nil || !s.remoteMCP.Enabled() || user == "" {
		return out
	}
	bundledNames := s.bundledConnectorNames()
	add := func(srv store.RemoteMCPServer) {
		key := strings.ToLower(strings.TrimSpace(srv.Name))
		if key == "" || bundledNames[key] {
			return
		}
		if out[key] == nil {
			out[key] = map[string]bool{}
		}
		out[key][srv.Account] = true
	}
	if own, err := s.remoteMCP.ListServers(ctx, user); err == nil {
		for _, srv := range own {
			add(srv)
		}
	} else {
		logging.From(ctx).Error("mcp seats: remote server lookup failed", "user", safe.LogSafe(user), "err", safe.LogSafe(err.Error()))
	}
	if shared, err := s.remoteMCP.SharedWithMe(ctx, user); err == nil {
		for _, srv := range shared {
			add(srv)
		}
	} else {
		logging.From(ctx).Error("mcp seats: shared remote server lookup failed", "user", safe.LogSafe(user), "err", safe.LogSafe(err.Error()))
	}
	return out
}

// mcpAccountChoice is one connector's account choice as a client sends it: a
// single account name (the shape since #988) or a list of them when the
// conversation runs the connector as several accounts
// (docs/MULTI-ACCOUNT-CHATS.md). "" in a list is the default account.
type mcpAccountChoice []string

// UnmarshalJSON accepts a JSON string or an array of strings.
func (c *mcpAccountChoice) UnmarshalJSON(data []byte) error {
	if string(bytes.TrimSpace(data)) == "null" {
		*c = nil
		return nil
	}
	var one string
	if err := json.Unmarshal(data, &one); err == nil {
		*c = mcpAccountChoice{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(data, &many); err != nil {
		return errors.New("an account choice must be an account name or a list of account names")
	}
	*c = mcpAccountChoice(many)
	return nil
}

// mcpAccountsWire renders a stored seat map for a response: a connector on one
// account keeps the string it always had, and one on several accounts is the
// list, so a client that predates lists reads the same payload for every
// conversation that does not use them.
func mcpAccountsWire(accounts map[string]string) map[string]any {
	out := make(map[string]any, len(accounts))
	for name, value := range accounts {
		if store.IsMCPAccountList(value) {
			out[name] = store.SplitMCPAccounts(value)
			continue
		}
		out[name] = value
	}
	return out
}

// cleanMCPAccounts validates a per-conversation seat map (#988): each key must
// be an optional connector the user can pick (bundled catalog or their hosted
// connections, matched lowercased like the opt-in list) and each value a seat
// that connector actually has — a bundled connector's provisioned account, or a
// hosted connection's labeled seat. Empty values are dropped (they mean "the
// default"). Unlike the opt-in list, an unknown seat is an ERROR, not a silent
// drop: a user who believes they picked "personal" must not quietly run as
// "work".
//
// A bundled connector may name several accounts, at most
// store.MaxMCPAccountsPerConnector, "" among them for the default account. The
// result holds them in one canonical order (the default first, then the
// catalog's order) encoded by store.JoinMCPAccounts, so the same choice always
// stores, binds and prompts identically whatever order it was ticked in. A
// hosted connection mounts one seat per conversation and refuses a list.
func (s *Server) cleanMCPAccounts(ctx context.Context, user string, accounts map[string]mcpAccountChoice) (map[string]string, error) {
	clean := map[string]string{}
	if len(accounts) == 0 {
		return clean, nil
	}
	bundled := map[string]agent.OptionalServerInfo{}
	if s.agent != nil {
		for _, info := range s.agent.MCPServerCatalog() {
			bundled[strings.ToLower(info.Name)] = info
		}
	}
	var remote map[string]map[string]bool
	var prefs map[string]store.ConnectorPref
	for rawName, choice := range accounts {
		name := strings.ToLower(strings.TrimSpace(rawName))
		if name == "" {
			continue
		}
		wanted := map[string]bool{}
		for _, a := range choice {
			wanted[strings.TrimSpace(a)] = true
		}
		// Only the default account (or nothing) is no override at all.
		if len(wanted) == 0 || (len(wanted) == 1 && wanted[""]) {
			continue
		}
		if info, ok := bundled[name]; ok {
			if len(wanted) > store.MaxMCPAccountsPerConnector {
				return nil, fmt.Errorf("connector %q can run as at most %d accounts in one chat", rawName, store.MaxMCPAccountsPerConnector)
			}
			ordered := make([]string, 0, len(wanted))
			if wanted[""] {
				ordered = append(ordered, "")
			}
			for _, a := range info.Accounts {
				if wanted[a] {
					ordered = append(ordered, a)
					delete(wanted, a)
				}
			}
			delete(wanted, "")
			for a := range wanted {
				return nil, fmt.Errorf("unknown account %q for connector %q", a, rawName)
			}
			// Stored as the turn will read it: "" beside the account that is
			// the user's own default names one account twice, and the answer
			// the picker reconciles against must not count it as two.
			if len(ordered) > 1 {
				if prefs == nil {
					prefs = s.connectorPrefsOrNone(ctx, user)
				}
				_, _, prefSeat := bundledPrefFor(prefs, info)
				ordered = bundledChosenAccounts(info, store.JoinMCPAccounts(ordered), prefSeat)
			}
			if joined := store.JoinMCPAccounts(ordered); joined != "" {
				clean[info.Name] = joined
			}
			continue
		}
		if remote == nil {
			remote = s.remoteSeatCatalog(ctx, user)
		}
		seats, ok := remote[name]
		if !ok {
			return nil, fmt.Errorf("unknown connector %q", rawName)
		}
		if len(wanted) > 1 {
			return nil, fmt.Errorf("connection %q runs as one account per chat", rawName)
		}
		var acct string
		for a := range wanted {
			acct = a
		}
		label, err := store.CanonicalRemoteMCPAccount(acct)
		if err != nil {
			return nil, err
		}
		if label == "" || !seats[label] {
			return nil, fmt.Errorf("unknown account %q for connection %q", acct, rawName)
		}
		clean[name] = label
	}
	return clean, nil
}

// connectorPrefsOrNone reads the user's connections-page prefs, or an empty,
// non-nil map when they cannot be read (operator defaults, as every other
// reader of them falls back to).
func (s *Server) connectorPrefsOrNone(ctx context.Context, user string) map[string]store.ConnectorPref {
	if s.store != nil {
		if prefs, err := s.store.ListConnectorPrefs(ctx, user); err == nil && prefs != nil {
			return prefs
		}
	}
	return map[string]store.ConnectorPref{}
}

// primaryMCPAccount is the first account of a stored choice, the one a row's
// `account` field has always carried ("" = the default account).
func primaryMCPAccount(value string) string {
	if list := store.SplitMCPAccounts(value); len(list) > 0 {
		return list[0]
	}
	return ""
}

// optionalServerWhitelist returns the set of server names a conversation may
// opt into, keyed lowercase (the canonical form of the persisted opt-in
// list): the bundle Optional catalog (frozen at boot) merged with the remote
// (hosted) MCP servers the caller can use — their own rows (#443) plus rows
// shared with them (#443 follow-up). Without the remote legs, a usable
// server's name is silently dropped by the opt-in intersection, so it can
// never reach conv.OptionalMCPServersEnabled — and the overlay gate in
// RunTurn then skips it on every turn, making the connection unusable in
// chat. Remote rows are included regardless of status or connector prefs: a
// needs_reauth or prefs-disabled server must stay valid so a full-set POST
// from the Tools picker doesn't silently drop its enablement while the user
// re-authorizes or re-enables it (the run-time filter in
// ConnectedServersForUser still governs what actually reaches a turn).
// Best-effort on the remote legs — a lookup failure degrades to whatever did
// resolve rather than failing the caller's request.
func (s *Server) optionalServerWhitelist(ctx context.Context, user string) map[string]bool {
	valid, _ := s.optionalServerWhitelistComplete(ctx, user)
	return valid
}

// optionalServerWhitelistComplete is optionalServerWhitelist plus whether
// every lookup behind it succeeded: false when a hosted-connection lookup
// failed, so a name missing from the set may still be one of the caller's
// hosted connections. A caller that refuses names outside the set needs that
// answer; one that drops them (the pickers) does not.
func (s *Server) optionalServerWhitelistComplete(ctx context.Context, user string) (map[string]bool, bool) {
	valid := make(map[string]bool)
	complete := true
	if s.agent != nil {
		for _, info := range s.agent.MCPServerCatalog() {
			valid[strings.ToLower(info.Name)] = true
		}
	}
	if s.remoteMCP != nil && s.remoteMCP.Enabled() && user != "" {
		bundledNames := s.bundledConnectorNames()
		if servers, err := s.remoteMCP.ListServers(ctx, user); err == nil {
			for _, srv := range servers {
				key := strings.ToLower(strings.TrimSpace(srv.Name))
				if key != "" && !bundledNames[key] {
					valid[key] = true
				}
			}
		} else {
			complete = false
			logging.From(ctx).Error("mcp opt-in: remote server lookup failed", "user", safe.LogSafe(user), "err", safe.LogSafe(err.Error()))
		}
		if shared, err := s.remoteMCP.SharedWithMe(ctx, user); err == nil {
			for _, srv := range shared {
				key := strings.ToLower(strings.TrimSpace(srv.Name))
				if key != "" && !bundledNames[key] {
					valid[key] = true
				}
			}
		} else {
			complete = false
			logging.From(ctx).Error("mcp opt-in: shared remote server lookup failed", "user", safe.LogSafe(user), "err", safe.LogSafe(err.Error()))
		}
	}
	return valid, complete
}

// normalizeOptionalServerNames is the canonical spelling of an
// optional-connector list: each name trimmed and lowercased (the whitelist's
// keys), blanks and duplicates removed, sorted. Never nil, so an empty result
// still reads as "none" rather than "unset".
func normalizeOptionalServerNames(names []string) []string {
	seen := make(map[string]bool, len(names))
	clean := make([]string, 0, len(names))
	for _, n := range names {
		n = strings.ToLower(strings.TrimSpace(n))
		if n == "" || seen[n] {
			continue
		}
		seen[n] = true
		clean = append(clean, n)
	}
	sort.Strings(clean)
	return clean
}

// cleanOptionalServerNames is a chat's opt-in list as the server stores it:
// normalizeOptionalServerNames, then only the names in valid
// (optionalServerWhitelist), the rest dropped. Every list a chat starts from
// goes through it: the pre-chat picker's (seedConversationMCP), the Tools
// picker's (POST /conversations/{id}/mcp-servers), and a project's curated
// list when a chat inherits it. Never nil.
func cleanOptionalServerNames(names []string, valid map[string]bool) []string {
	norm := normalizeOptionalServerNames(names)
	clean := norm[:0]
	for _, n := range norm {
		if valid[n] {
			clean = append(clean, n)
		}
	}
	return clean
}

// effectiveOptionalMCPServersForCaller returns the conversation's enabled
// optional MCP servers for user. For non-owner participants (whose
// conv.OptionalMCPServersEnabled is nil for JSON redaction and whose raw list
// is held in conv.ParticipantOptionalMCPServers), the list is intersected with
// the caller's optionalServerWhitelist so bundled and caller-accessible
// connectors remain enabled for participant turns without leaking private
// owner-only remote MCP names.
func (s *Server) effectiveOptionalMCPServersForCaller(ctx context.Context, user string, conv *store.Conversation) []string {
	if conv == nil {
		return nil
	}
	raw := conv.OptionalMCPServersEnabled
	if len(raw) == 0 {
		raw = conv.ParticipantOptionalMCPServers
	}
	if len(raw) == 0 {
		return nil
	}
	isOwner := (conv.UserEmail == "" && len(conv.OptionalMCPServersEnabled) > 0) ||
		(conv.UserEmail != "" && pgtext.SameEmail(conv.UserEmail, user))
	if isOwner && (s.remoteMCP == nil || !s.remoteMCP.Enabled()) {
		return raw
	}
	if s.agent == nil {
		return raw
	}
	valid := s.optionalServerWhitelist(ctx, user)
	out := make([]string, 0, len(raw))
	for _, n := range raw {
		key := strings.ToLower(strings.TrimSpace(n))
		if valid[key] {
			out = append(out, n)
		}
	}
	return out
}

// handleConversationMCPServersGet serves GET /conversations/{id}/mcp-servers.
//
// Per-conversation MCP-server catalog. Response shape:
//
//	{ "servers": [{ name, description, tools: [...], tool_count,
//	                enabled }, ...] }
//
// `enabled` is true when the conversation currently opted an Optional server
// in. Non-optional servers are also listed as locked `always_on` status rows;
// their enabled state is live discovery availability, never conversation
// state. Reads from Manager's frozen catalogs + the conversation's fresh
// opt-in list from Postgres.
func (s *Server) handleConversationMCPServersGet(w http.ResponseWriter, r *http.Request, user, _ string, conv *store.Conversation) {
	eff := s.effectiveOptionalMCPServersForCaller(r.Context(), user, conv)
	enabled := make(map[string]bool, len(eff))
	for _, n := range eff {
		enabled[n] = true
	}
	// Availability layer: a connector the user disabled on the connections
	// page never appears in the conversation picker. Best-effort — a prefs
	// read failure falls back to the full catalog rather than failing the
	// settings read.
	prefs, perr := s.store.ListConnectorPrefs(r.Context(), user)
	if perr != nil {
		prefs = nil
	}
	cats := s.connectorCategories()
	servers := s.alwaysOnMCPServerCatalogEntries()
	// Connectors listed only so they can be switched off: the user turned
	// them off under Settings → Connections, and no turn runs them.
	var turnedOff map[string]bool
	for _, info := range s.agent.MCPServerCatalog() {
		avail, _, seat := bundledPrefFor(prefs, info)
		if !avail && !enabled[info.Name] {
			// Hidden unless the conversation already opted it in before the
			// user disabled it (then it stays visible so it can be turned off).
			continue
		}
		if !avail {
			if turnedOff == nil {
				turnedOff = map[string]bool{}
			}
			turnedOff[info.Name] = true
		}
		row := map[string]any{
			"name":         info.Name,
			"display_name": info.DisplayName,
			"description":  info.Description,
			"tools":        info.Tools,
			"tool_count":   info.ToolCount,
			"enabled":      enabled[info.Name],
			"beta":         info.Beta,
			// Separate group so adding this longer key doesn't re-align
			// the block above.
			"enabled_by_default": info.EnabledByDefault,
			// Seat pick (#988): provisioned seats + this conversation's
			// override ("" = the user's connections-page default).
			"accounts":        info.Accounts,
			"account":         primaryMCPAccount(conv.MCPAccounts[info.Name]),
			"default_account": seat,
			"category":        categoryFor(cats, info.Name),
			"status":          optionalConnectorStatus(info),
		}
		// Several accounts in this conversation (docs/MULTI-ACCOUNT-CHATS.md).
		// A stored list is read against the live catalog exactly as the turn
		// reads it (bundledChosenAccounts), so the picker never shows an
		// account that was since removed from the box, or counts the user's
		// default twice, while the turn runs without it. A row on one account
		// has no selected_accounts and is the payload it always was.
		if stored := conv.MCPAccounts[info.Name]; store.IsMCPAccountList(stored) {
			chosen := bundledChosenAccounts(info, stored, seat)
			row["account"] = chosen[0]
			if len(chosen) > 1 {
				row["selected_accounts"] = chosen
			}
		}
		servers = append(servers, row)
	}
	servers = append(servers, s.needsSetupCatalogEntries(servers)...)
	// Per-user remote (hosted) MCP servers (#443): merge the caller's
	// connected servers so the per-conversation Tools picker can toggle
	// them — mirroring the startup catalog (listMCPServerCatalog), which
	// already lists them as toggleable. Without this merge an existing
	// conversation had no way to enable a remote server at all. Enabled
	// state is looked up lowercased: the persisted opt-in list is
	// canonical lowercase while remote names keep the case the user
	// typed. One entry per connection NAME with its seats (#988). Best-effort
	// — a lookup error never breaks the catalog.
	if s.remoteMCP != nil && s.remoteMCP.Enabled() {
		if conns, err := s.remoteMCP.ConnectedServersForUser(r.Context(), user); err == nil {
			bundledNames := s.bundledConnectorNames()
			catalog := s.effectiveRemoteCatalog(r.Context())
			for _, g := range agent.GroupRemoteMCPSeats(conns) {
				if bundledNames[strings.ToLower(strings.TrimSpace(g.Name))] {
					continue
				}
				servers = append(servers, s.remoteCatalogEntry(g, enabled[strings.ToLower(g.Name)], conv.MCPAccounts[strings.ToLower(g.Name)], catalog))
			}
		} else {
			logging.From(r.Context()).Error("mcp catalog: remote server lookup failed", "user", user, "err", err)
		}
	}
	// What a chat turn can call: interactive_hidden_tools are not offered
	// (mcp_servers_hidden.go).
	servers = hideInteractiveHiddenTools(servers)
	writeJSON(w, r, s.withAccountGroups(r.Context(), map[string]any{"servers": servers, "categories": s.clientConfig.ConnectorCategories()}, servers, turnedOff))
}

// handleConversationMCPServersSet serves POST /conversations/{id}/mcp-servers.
//
// Body: { "enabled_optional": ["gamma", ...], "accounts": {"gamma": "work"} }
// (an account value may be a list, {"gamma": ["", "work"]}, to run a bundled
// connector as several accounts: docs/MULTI-ACCOUNT-CHATS.md) — both full sets, replacing the previous opt-in list and the previous seat
// overrides (#988). Unknown / non-optional server names are dropped
// silently; the server's catalog is the authoritative whitelist. An unknown
// SEAT, by contrast, is a 400: silently running as a different account is
// the failure this feature exists to prevent. "accounts" omitted = clear
// every override (a client that never sends it keeps pre-#988 behaviour:
// the user's defaults).
func (s *Server) handleConversationMCPServersSet(w http.ResponseWriter, r *http.Request, user, id string, conv *store.Conversation) {
	var req struct {
		EnabledOptional []string                    `json:"enabled_optional"`
		Accounts        map[string]mcpAccountChoice `json:"accounts"`
	}
	if !decodeJSONBody(w, r, &req) {
		return
	}
	unlock := s.connectorLocks.lock(id)
	defer unlock()

	accounts, err := s.cleanMCPAccounts(r.Context(), user, req.Accounts)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	// Intersect with the known-optional whitelist (bundle catalog +
	// the caller's remote servers) so a bad frontend can't persist
	// garbage. Dedup + sort for a canonical payload.
	valid := s.optionalServerWhitelist(r.Context(), user)
	clean := cleanOptionalServerNames(req.EnabledOptional, valid)
	ownerEmail := convOwnerEmail(conv, user)
	isOwner := conv == nil || conv.UserEmail == "" || pgtext.SameEmail(conv.UserEmail, user)
	callerEmail := strings.TrimSpace(user)
	if callerEmail == "" {
		callerEmail = ownerEmail
	}
	// Preserve another user's private remote connectors that were hidden
	// from this caller's picker so toggling a shared connector never wipes
	// another user's private remote server opt-ins.
	merged := append([]string(nil), clean...)
	mergedSeen := make(map[string]bool, len(merged))
	for _, n := range merged {
		mergedSeen[n] = true
	}
	if fresh, ferr := s.getOwnedOrMultiplayerConversation(r.Context(), user, id); ferr != nil {
		writeInternalError(w, r, ferr)
		return
	} else if fresh != nil {
		conv = fresh
	} else if !isOwner {
		http.Error(w, "conversation not found", http.StatusNotFound)
		return
	}
	for _, raw := range rawConversationOptionalMCPServers(conv) {
		norm := strings.ToLower(strings.TrimSpace(raw))
		if norm != "" && !valid[norm] && !mergedSeen[norm] {
			mergedSeen[norm] = true
			merged = append(merged, norm)
		}
	}
	sort.Strings(merged)
	persisted := merged
	if err := s.store.SetOptionalMCPServers(r.Context(), callerEmail, id, persisted); err != nil {
		writeConversationMutationError(w, r, err)
		return
	}
	mergedAccounts := make(map[string]string)
	if ownerConv, gerr := s.store.Get(r.Context(), ownerEmail, id); gerr == nil && ownerConv != nil {
		if isOwner {
			for k, v := range ownerConv.RawMCPAccounts {
				if strings.HasPrefix(k, "mp-user:") {
					mergedAccounts[k] = v
				}
			}
		} else {
			prefix := store.MultiplayerMCPAccountPrefix(user)
			for k, v := range ownerConv.RawMCPAccounts {
				if !strings.HasPrefix(k, prefix) {
					mergedAccounts[k] = v
				}
			}
		}
	}
	if isOwner {
		for k, v := range accounts {
			if !strings.HasPrefix(k, "mp-user:") {
				mergedAccounts[k] = v
			}
		}
	} else {
		prefix := store.MultiplayerMCPAccountPrefix(user)
		for k, v := range accounts {
			mergedAccounts[prefix+k] = v
		}
	}
	if err := s.store.SetConversationMCPAccounts(r.Context(), callerEmail, id, mergedAccounts); err != nil {
		writeConversationMutationError(w, r, err)
		return
	}
	writeJSON(w, r, map[string]any{"enabled_optional": clean, "accounts": mcpAccountsWire(accounts)})
}
