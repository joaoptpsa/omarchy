package usage

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// opencode keeps several sign-ins itself, active or not.
func TestOpenCodeAccounts(t *testing.T) {
	home := setupIsolatedHome(t)
	sqlite := findSystemTool("/usr/bin/sqlite3", "sqlite3")
	if sqlite == "" {
		t.Skip("sqlite3 not installed")
	}
	database := filepath.Join(home, ".local", "share", "opencode", "opencode.db")
	if err := os.MkdirAll(filepath.Dir(database), 0o755); err != nil {
		t.Fatal(err)
	}
	execute := func(sql string) {
		t.Helper()
		if out, err := exec.Command(sqlite, database, sql).CombinedOutput(); err != nil {
			t.Fatalf("sqlite: %v: %s", err, out)
		}
	}
	execute("CREATE TABLE credential (id TEXT, integration_id TEXT, label TEXT, value TEXT, active INTEGER, time_created INTEGER, time_updated INTEGER);")

	signIn := func(id, integration, label string, active int, token, org string, expires time.Duration) {
		t.Helper()
		value := map[string]any{"type": "key", "key": token}
		if org != "" {
			email := "work@example.com"
			if org == "org-home" {
				email = "me@example.com"
			}
			value = map[string]any{
				"type": "oauth", "access": token, "expires": time.Now().Add(expires).UnixMilli(),
				"metadata": map[string]any{"orgID": org, "email": email},
			}
		}
		raw, _ := json.Marshal(value)
		execute(fmt.Sprintf("INSERT INTO credential VALUES (%s, %s, %s, %s, %d, (SELECT count(*) FROM credential), 0);",
			sqlQuote(id), sqlQuote(integration), sqlQuote(label), sqlQuote(string(raw)), active))
	}

	type plan struct{ percent, resetDays int }
	plans := map[string]plan{"key-home": {10, 9}, "session-home": {10, 9}, "session-work": {40, 5}, "session-rival": {70, 3}}
	now := time.Now().UTC()
	var asked []string
	withMockHTTP(t, func(r *http.Request) (*http.Response, error) {
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		asked = append(asked, token+" "+r.Header.Get(opencodeConsoleOrgHdr))
		windows := map[string]any{}
		for _, name := range []string{"rolling", "weekly", "monthly"} {
			windows[name] = map[string]any{
				"status": "ok", "percent": plans[token].percent,
				"resetsAt": now.AddDate(0, 0, plans[token].resetDays).Format(time.RFC3339),
			}
		}
		return jsonResponse(200, map[string]any{"usage": windows}), nil
	})

	collect := func() (map[string]any, []map[string]any) {
		record := collectOpenCode(CollectOptions{Force: true, Snapshot: NewSharedSnapshot(false)})
		return record, sliceOfMaps(record["accounts"])
	}
	expect := func(name string, got, want any) {
		t.Helper()
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %v, want %v", name, got, want)
		}
	}
	column := func(accounts []map[string]any, key string) []any {
		var values []any
		for _, account := range accounts {
			values = append(values, account[key])
		}
		return values
	}

	signIn("c-key", "opencode-go", "Key", 1, "key-home", "", 0)
	record, accounts := collect()
	expect("one sign-in lists no accounts", len(accounts), 0)
	expect("one sign-in is the record", sliceOfMaps(record["limits"])[0]["percent"], 0.1)

	signIn("c-home", "opencode", "Home", 1, "session-home", "org-home", time.Hour)
	_, accounts = collect()
	expect("a key and a session on the same plan are one account", len(accounts), 0)

	signIn("c-work", "opencode", "Work", 0, "session-work", "org-work", time.Hour)
	_, accounts = collect()
	expect("every plan is an account", column(accounts, "id"), []any{"c-key,c-home", "c-work"})
	expect("the session names the plan", column(accounts, "label"), []any{"Home", "Work"})
	expect("accounts carry their email", column(accounts, "email"), []any{"me@example.com", "work@example.com"})
	expect("only the plan in use is active", column(accounts, "active"), []any{true, false})
	expect("each account has its own limits", sliceOfMaps(accounts[1]["limits"])[0]["percent"], 0.4)
	expect("each session asks for its own workspace", slices.Contains(asked, "session-work org-work"), true)

	signIn("c-rival", "opencode", "Rival", 0, "session-rival", "org-rival", time.Hour)
	_, accounts = collect()
	expect("workspaces sharing an email are told apart by id", column(accounts, "email"), []any{"me@example.com", "", ""})

	// Signing in to a workspace again leaves two sessions, one of them active.
	signIn("c-again", "opencode", "Home again", 0, "session-home", "org-home", time.Hour)
	_, accounts = collect()
	expect("a plan signed in to twice is one account", accounts[0]["id"], "c-key,c-home,c-again")
	expect("and in use through either", accounts[0]["active"], true)

	// opencode renews only the session in use, so another lapses unasked.
	signIn("c-idle", "opencode", "Idle", 0, "session-idle", "org-idle", -time.Minute)
	_, accounts = collect()
	idle := accounts[len(accounts)-1]
	expect("an unrenewed session is listed", idle["label"], "Idle")
	expect("but not called expired", idle["usageStatusText"], "OpenCode limits unavailable")
	expect("nor asked for", slices.Contains(asked, "session-idle org-idle"), false)
}
