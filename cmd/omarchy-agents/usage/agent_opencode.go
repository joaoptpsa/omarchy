package usage

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	opencodeAPIBase        = "https://opencode.ai"
	opencodeUsagePath      = "/zen/go/v1/usage"
	opencodeConsolePath    = "/inference/go/v1/usage"
	opencodeConsoleOrgHdr  = "x-opencode-org-id"
	opencodeConsoleExpired = "OpenCode's Console session has expired. Run `opencode auth login` to refresh it."
	opencodeNoPlanSecs     = 3600.0
)

var opencodeProviderSet = map[string]bool{"opencode": true, "opencode-go": true}

type opencodeCredential struct {
	token   string
	url     string
	headers map[string]string
	expired bool
}

func opencodeModelName(raw string) string {
	v := lastPathSegment(raw, "")
	if idx := strings.Index(v, ":"); idx >= 0 {
		v = v[:idx]
	}
	if v == "" {
		v = "opencode"
	}
	if len(v) >= 3 && strings.ToLower(v[:3]) == "glm" {
		v = "GLM" + v[3:]
	}
	return v
}

func opencodeReadAuthKey(path string) string {
	parsed := ReadJSON(path)
	for _, prov := range []string{"opencode", "opencode-go"} {
		entry, ok := parsed[prov]
		if !ok {
			continue
		}
		if m, ok := entry.(map[string]any); ok {
			entry = m["key"]
		}
		if s, ok := entry.(string); ok {
			s = strings.TrimSpace(s)
			if s != "" && !strings.HasPrefix(s, "!") && !strings.HasPrefix(s, "$") {
				return s
			}
		}
	}
	return ""
}

// opencodeParseStoreCredential reads a stored credential value as what asks for
// its meters, or nil, and the metadata a Console session carries.
func opencodeParseStoreCredential(raw string) (*opencodeCredential, map[string]any) {
	var val map[string]any
	if json.Unmarshal([]byte(raw), &val) != nil {
		return nil, nil
	}
	switch val["type"] {
	case "key":
		if key := strings.TrimSpace(Str(val["key"])); key != "" {
			return &opencodeCredential{token: key, url: opencodeAPIBase + opencodeUsagePath, headers: map[string]string{}}, nil
		}
	case "oauth":
		if access := strings.TrimSpace(Str(val["access"])); access != "" {
			metadata := Obj(val["metadata"])
			headers := map[string]string{}
			if org := strings.TrimSpace(Str(metadata["orgID"])); org != "" {
				headers[opencodeConsoleOrgHdr] = org
			}
			expires := Number(val["expires"])
			return &opencodeCredential{
				token:   access,
				url:     opencodeAPIBase + opencodeConsolePath,
				headers: headers,
				expired: expires > 0 && expires <= NowMs(),
			}, metadata
		}
	}
	return nil, nil
}

func opencodeReadStoreCredentials(dbPath string) ([]string, *opencodeCredential) {
	if !fileExists(dbPath) {
		return nil, nil
	}
	q := "SELECT integration_id, value FROM credential WHERE active = 1 AND integration_id IN ('opencode-go', 'opencode') ORDER BY integration_id = 'opencode-go' DESC, time_updated DESC;"
	rows, err := sqliteQueryJSON(dbPath, q, sqliteDefaultTimeout)
	if err != nil {
		return nil, nil
	}
	var keys []string
	var console *opencodeCredential
	for _, r := range rows {
		cred, _ := opencodeParseStoreCredential(Str(r["value"]))
		if cred == nil {
			continue
		}
		if cred.url == opencodeAPIBase+opencodeUsagePath {
			keys = append(keys, cred.token)
		} else if console == nil {
			console = cred
		}
	}
	return keys, console
}

// opencodeAccount is one sign-in in opencode's database, active or not. Each
// integration has an active one of its own, so two can be in use at once.
type opencodeAccount struct {
	id, integration, label, email, org string
	active                             bool
	credential                         opencodeCredential
}

func opencodeStoredAccounts(dbPath string) []opencodeAccount {
	if !fileExists(dbPath) {
		return nil
	}
	q := "SELECT id, integration_id, label, active, value FROM credential WHERE integration_id IN ('opencode-go', 'opencode') ORDER BY time_created, id;"
	rows, err := sqliteQueryJSON(dbPath, q, sqliteDefaultTimeout)
	if err != nil {
		return nil
	}
	var accounts []opencodeAccount
	for _, r := range rows {
		cred, metadata := opencodeParseStoreCredential(Str(r["value"]))
		if cred == nil {
			continue
		}
		accounts = append(accounts, opencodeAccount{
			id:          Str(r["id"]),
			integration: Str(r["integration_id"]),
			label:       Str(r["label"]),
			email:       Str(metadata["email"]),
			org:         Str(metadata["orgID"]),
			active:      Number(r["active"]) == 1,
			credential:  *cred,
		})
	}
	return accounts
}

// opencodeUnrenewedLimits are the kept limits of a session opencode hasn't
// renewed: it only renews the one in use, so a lapsed one isn't a sign-in to
// repeat, only to switch to.
func opencodeUnrenewedLimits(cred opencodeCredential) opencodeLimits {
	result := opencodeLimits{authHelp: "OpenCode renews this sign-in when you switch to it."}
	noPlan := false
	if cache, _ := NewLimitsCache("opencode", "limits", cred.token); cache != nil {
		result.setAnswer(cache.Limits, cache.FetchedAt, true)
		noPlan = cache.Data["noPlan"] == true
	}
	if len(result.limits) == 0 && !noPlan {
		result.usageStatus = "OpenCode limits unavailable"
	}
	return result
}

// opencodePlan is an account line for one Go plan, and the sign-ins on it.
type opencodePlan struct {
	entry        map[string]any
	monthly, org string
	inUse        map[string]bool // by integration
}

// opencodeAccounts are the record's accounts: one per Go plan signed in to
// here. A sign-in without a plan has no meters to tell apart, so it gets none.
func opencodeAccounts(stored []opencodeAccount, force bool) []map[string]any {
	var plans []*opencodePlan
	for _, account := range stored {
		var limits opencodeLimits
		if account.credential.expired && !account.active {
			limits = opencodeUnrenewedLimits(account.credential)
		} else {
			limits = opencodeCollectLimits([]opencodeCredential{account.credential}, force)
		}
		if len(limits.limits) == 0 && limits.usageStatus == "" {
			continue
		}
		plan := &opencodePlan{
			entry: AccountEntry(map[string]any{
				"id": account.id, "label": account.label, "email": account.email, "active": account.active,
			}, map[string]any{
				"limits": limits.limits, "live": !limits.stale, "fetchedAtMs": limits.fetchedAt, "retryAdvised": limits.retryAdvised,
				"usageStatusText": limits.usageStatus, "authHelpText": limits.authHelp,
			}, limits.tierLabel, nil),
			org:   account.org,
			inUse: map[string]bool{account.integration: account.active},
		}
		for _, limit := range limits.limits {
			if limit["label"] == "Monthly" {
				plan.monthly = Str(limit["resetsAt"])
			}
		}
		if twin := opencodeSamePlan(plans, plan); twin != nil {
			twin.merge(plan)
		} else {
			plans = append(plans, plan)
		}
	}
	if len(plans) < 2 {
		return nil
	}
	// The panel keys a line by its email, which two workspaces can share.
	emails := map[string]int{}
	for _, plan := range plans {
		emails[Str(plan.entry["email"])]++
	}
	accounts := make([]map[string]any, 0, len(plans))
	for _, plan := range plans {
		if emails[Str(plan.entry["email"])] > 1 {
			plan.entry["email"] = ""
		}
		accounts = append(accounts, plan.entry)
	}
	return accounts
}

// opencodeSamePlan finds the plan another sign-in is on. A key and a Console
// session can be the same one, and only the session names its workspace: the
// plan's own monthly reset is what they share.
func opencodeSamePlan(plans []*opencodePlan, other *opencodePlan) *opencodePlan {
	for _, plan := range plans {
		if (other.monthly != "" && other.monthly == plan.monthly) || (other.org != "" && other.org == plan.org) {
			return plan
		}
	}
	return nil
}

// merge adds another sign-in on the same plan. The id names both, so switching
// to it or removing it takes both along, and the plan is in use once it holds
// the active sign-in of every integration it's signed in to.
func (p *opencodePlan) merge(other *opencodePlan) {
	id := Str(p.entry["id"]) + "," + Str(other.entry["id"])
	for integration, active := range other.inUse {
		p.inUse[integration] = p.inUse[integration] || active
	}
	// The one still signed in speaks for both, then the one with an email.
	signedIn, otherSignedIn := p.entry["usageStatusText"] == "", other.entry["usageStatusText"] == ""
	if otherSignedIn != signedIn && otherSignedIn || otherSignedIn == signedIn && p.entry["email"] == "" && other.entry["email"] != "" {
		p.entry, p.monthly, p.org = other.entry, other.monthly, other.org
	}
	inUse := true
	for _, active := range p.inUse {
		inUse = inUse && active
	}
	p.entry["id"], p.entry["active"] = id, inUse
}

func opencodeCredentialCandidates() []opencodeCredential {
	storeKeys, console := opencodeReadStoreCredentials(OpenCodeDB())
	tokens := []string{
		strings.TrimSpace(os.Getenv("OPENCODE_API_KEY")),
		strings.TrimSpace(os.Getenv("OPENCODE_GO_API_KEY")),
	}
	tokens = append(tokens, storeKeys...)
	tokens = append(tokens,
		opencodeReadAuthKey(filepath.Join(DataHome(), "opencode", "auth.json")),
		opencodeReadAuthKey(filepath.Join(piAgentDir(), "auth.json")),
		opencodeReadAuthKey(filepath.Join(homeDir(), ".omp", "agent", "auth.json")),
	)
	var cands []opencodeCredential
	seen := map[string]bool{}
	for _, t := range tokens {
		if t != "" && !seen[t] {
			seen[t] = true
			cands = append(cands, opencodeCredential{token: t, url: opencodeAPIBase + opencodeUsagePath, headers: map[string]string{}})
		}
	}
	if console != nil {
		cands = append(cands, *console)
	}
	return cands
}

func opencodeParseUsage(payload map[string]any) []map[string]any {
	usage := payload
	if u, ok := payload["usage"].(map[string]any); ok {
		usage = u
	}
	specs := []struct{ name, label string }{
		{"rolling", "Rolling (5h)"},
		{"weekly", "Weekly (7-day)"},
		{"monthly", "Monthly"},
	}
	var limits []map[string]any
	for _, sp := range specs {
		win, ok := usage[sp.name].(map[string]any)
		if !ok {
			win, ok = payload[sp.name+"Usage"].(map[string]any)
		}
		if !ok {
			continue
		}
		rawPct, has := win["percent"]
		if !has {
			rawPct = win["usagePercent"]
		}
		f, fOK := strictFloat(rawPct)
		if !fOK {
			continue
		}
		pct := f / 100.0
		if pct < 0 {
			continue
		}
		if Str(win["status"]) == "rate-limited" {
			pct = 1.0
		}
		resetsAt := ""
		if s, ok := win["resetsAt"].(string); ok && strings.TrimSpace(s) != "" {
			if _, tOK := parseISO(s); tOK {
				resetsAt = strings.TrimSpace(s)
			}
		}
		if resetsAt == "" {
			if secs := Number(win["resetInSec"]); secs > 0 && secs <= 9_000_000_000 {
				resetsAt = FormatISOUTC(time.Now().UTC().Add(time.Duration(secs) * time.Second))
			}
		}
		limits = append(limits, map[string]any{
			"label":    sp.label,
			"percent":  math.Max(0.0, math.Min(1.0, pct)),
			"resetsAt": resetsAt,
		})
	}
	return limits
}

func opencodeProbeLimits(cred opencodeCredential) map[string]any {
	headers := map[string]string{
		"Authorization": "Bearer " + cred.token,
		"Accept":        "application/json",
		"User-Agent":    "omarchy-agent-usage-opencode/1.0",
	}
	for k, v := range cred.headers {
		headers[k] = v
	}
	raw, err := OpenJSON("GET", cred.url, headers, nil, 10*time.Second, HTTPBodyLimit)
	if err != nil {
		if he, ok := err.(*HTTPError); ok {
			if he.Transport {
				return map[string]any{"ok": false, "transport": true, "helpText": "Couldn't reach OpenCode's usage endpoint. Retrying shortly. Local OpenCode stats are still shown."}
			}
			if he.Status == 401 {
				return map[string]any{"ok": false, "refused": true, "helpText": "OpenCode rejected the saved key. Reconnect OpenCode Go with /connect in the TUI, or set OPENCODE_API_KEY."}
			}
			if he.Status == 403 {
				return map[string]any{"ok": false, "noPlan": true}
			}
			if he.Status != 0 {
				return map[string]any{"ok": false, "helpText": fmt.Sprintf("OpenCode's usage endpoint returned status %d. Local OpenCode stats are still shown.", he.Status)}
			}
		}
		return map[string]any{"ok": false, "helpText": "OpenCode's usage endpoint returned no data. Local OpenCode stats are still shown."}
	}
	payload, ok := raw.(map[string]any)
	if !ok || len(payload) == 0 {
		return map[string]any{"ok": false, "helpText": "OpenCode's usage endpoint returned no data. Local OpenCode stats are still shown."}
	}
	limits := opencodeParseUsage(payload)
	if len(limits) == 0 {
		return map[string]any{"ok": false, "helpText": "OpenCode's usage endpoint returned no quota windows. Local OpenCode stats are still shown."}
	}
	return map[string]any{"ok": true, "limits": limits}
}

type opencodeLimits struct {
	limits                           []map[string]any
	tierLabel, usageStatus, authHelp string
	retryAdvised, stale              bool
	fetchedAt                        int64
}

// setAnswer takes limits as the answer; none at all means no plan to name.
func (l *opencodeLimits) setAnswer(limits []map[string]any, fetchedAt int64, stale bool) {
	if len(limits) == 0 {
		l.limits, l.tierLabel, l.fetchedAt, l.stale = []map[string]any{}, "", 0, false
		return
	}
	l.limits, l.tierLabel, l.fetchedAt, l.stale = limits, "Go", fetchedAt, stale
}

// opencodeCollectLimits asks with each credential in turn until one answers.
func opencodeCollectLimits(candidates []opencodeCredential, force bool) opencodeLimits {
	result := opencodeLimits{limits: []map[string]any{}}
	type refusedInfo struct {
		probe     map[string]any
		fallback  []map[string]any
		fetchedAt int64
		expired   bool
	}
	var refused *refusedInfo
	noPlan := false
	done := false

	for _, cand := range candidates {
		cache, _ := NewLimitsCache("opencode", "limits", cand.token)
		fallback := []map[string]any{}
		var cFetched int64
		if cache != nil {
			fallback = cache.Limits
			cFetched = cache.FetchedAt
			if cache.Data["noPlan"] == true && !force && cache.YoungerThan(opencodeNoPlanSecs) {
				noPlan = true
				continue
			}
			if cache.Fresh(force, ProbeMinIntervalSeconds, false) {
				result.setAnswer(fallback, cFetched, false)
				done = true
				break
			}
		}
		probe := opencodeProbeLimits(cand)
		if probe["ok"] == true {
			lims := sliceOfMaps(probe["limits"])
			var savedAt int64
			if cache != nil {
				savedAt = cache.Save(lims, true, nil)
			} else {
				savedAt = NowMs()
			}
			result.setAnswer(lims, savedAt, false)
			done = true
			break
		}
		if probe["noPlan"] == true {
			if cache != nil {
				cache.Save([]map[string]any{}, true, map[string]any{"noPlan": true})
			}
			noPlan = true
			continue
		}
		if probe["refused"] == true {
			exp := cand.expired || (refused != nil && refused.expired)
			if refused == nil || (len(refused.fallback) == 0 && len(fallback) > 0) {
				refused = &refusedInfo{probe: probe, fallback: fallback, fetchedAt: cFetched, expired: exp}
			} else {
				refused.expired = exp
			}
			continue
		}
		result.retryAdvised = probe["transport"] == true
		result.setAnswer(fallback, cFetched, true)
		if len(fallback) > 0 {
			result.authHelp = Str(probe["helpText"])
		} else if !noPlan {
			result.usageStatus = "OpenCode limits unavailable"
			result.authHelp = Str(probe["helpText"])
		}
		done = true
		break
	}

	if !done && !noPlan && refused != nil {
		result.setAnswer(refused.fallback, refused.fetchedAt, true)
		result.usageStatus = "Sign-in expired"
		if refused.expired {
			result.authHelp = opencodeConsoleExpired
		} else {
			result.authHelp = Str(refused.probe["helpText"])
		}
	}
	return result
}

func collectOpenCode(opts CollectOptions) map[string]any {
	sources := append([]string{OpenCodeDB()}, PiSessionRoots()...)
	stats, _ := CachedScan("opencode", sources, ScanMaxAge(opts.Force, opts.LimitsOnly), func() (map[string]any, bool) {
		st := NewStats()
		accept := func(provider, model string, entry map[string]any) bool { return opencodeProviderSet[provider] }
		piRows, piOK := ScanPiSessions(opts.Snapshot, accept, nil)
		dbRows, dbOK := ScanOpenCode(opts.Snapshot, accept)
		for _, list := range [][]UsageRow{piRows, dbRows} {
			for _, r := range list {
				st.AddRow(r, opencodeModelName(r.Model))
			}
		}
		return st.Snapshot(), piOK && dbOK
	}, nil)

	// A lone sign-in is the record itself; several are asked first, so their
	// answers stand in for the record's own check.
	stored := opencodeStoredAccounts(OpenCodeDB())
	var accounts []map[string]any
	if len(stored) > 1 {
		accounts = opencodeAccounts(stored, opts.Force)
	}
	candidates := opencodeCredentialCandidates()
	signedIn := len(candidates) > 0
	answer := opencodeCollectLimits(candidates, opts.Force && len(stored) < 2)

	rec := BaseRecord("opencode", "OpenCode", map[string]any{
		"ready":           Number(stats["totalPrompts"]) > 0 || len(answer.limits) > 0 || signedIn,
		"hasLocalStats":   Number(stats["totalSessions"]) > 0 || Number(stats["totalPrompts"]) > 0 || hasModelUsage(stats),
		"tierLabel":       answer.tierLabel,
		"usageStatusText": answer.usageStatus,
		"authHelpText":    answer.authHelp,
		"limits":          answer.limits,
		"limitsStale":     answer.stale,
		"limitsFetchedAt": answer.fetchedAt,
	})
	for k, v := range stats {
		rec[k] = v
	}
	if answer.retryAdvised {
		rec["retryAdvised"] = true
	}
	if len(accounts) > 0 {
		rec["accounts"] = accounts
	}
	return rec
}
