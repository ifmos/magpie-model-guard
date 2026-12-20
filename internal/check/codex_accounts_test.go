package check

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func codexAccountFixtures(t *testing.T, logins []map[string]any) (*Store, *codexAccountController, string) {
	t.Helper()
	dir := t.TempDir()
	store, err := OpenStore(filepath.Join(dir, "guard.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	configDir := filepath.Join(dir, "magpie")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(logins)
	if err := os.WriteFile(filepath.Join(configDir, "logins.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	providers := []map[string]any{{"id": "codex", "name": "ChatGPT"}}
	pb, _ := json.Marshal(map[string]any{"providers": providers})
	if err := os.WriteFile(filepath.Join(configDir, "providers.json"), pb, 0o600); err != nil {
		t.Fatal(err)
	}
	return store, newCodexAccountController(nil, store, configDir), configDir
}

func readCodexProviderOff(t *testing.T, configDir string) bool {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(configDir, "providers.json"))
	if os.IsNotExist(err) {
		return false
	}
	if err != nil {
		t.Fatal(err)
	}
	var root struct {
		Providers []struct {
			ID  string `json:"id"`
			Off bool   `json:"off"`
		} `json:"providers"`
	}
	if err := json.Unmarshal(raw, &root); err != nil {
		t.Fatal(err)
	}
	for _, p := range root.Providers {
		if p.ID == "codex" {
			return p.Off
		}
	}
	return false
}

func TestCodexAccountIsolationUsesProviderSwitch(t *testing.T) {
	logins := []map[string]any{
		{"id": "aaaaaaaaaaaaaaaa", "agent": "codex", "user": "a@example.com", "on": true},
		{"id": "bbbbbbbbbbbbbbbb", "agent": "codex", "user": "b@example.com"},
	}
	store, ctrl, configDir := codexAccountFixtures(t, logins)
	if err := store.SaveCodexAccountTarget(&CodexAccountTarget{
		AccountID: "aaaaaaaaaaaaaaaa", User: "a@example.com", Model: "codex/gpt-5.4",
		Enabled: true, State: CodexStateIsolated, Isolated: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.syncAccountIsolation(context.Background()); err != nil {
		t.Fatal(err)
	}
	states, err := readCodexLoginStates(configDir)
	if err != nil {
		t.Fatal(err)
	}
	if states["aaaaaaaaaaaaaaaa"].On || !states["aaaaaaaaaaaaaaaa"].Paused {
		t.Fatalf("target still enabled: %+v", states)
	}
	if !states["bbbbbbbbbbbbbbbb"].On {
		t.Fatalf("fallback not enabled: %+v", states)
	}
	// Recovery restores both the account and the fallback's original state.
	if err := store.SaveCodexAccountTarget(&CodexAccountTarget{
		AccountID: "aaaaaaaaaaaaaaaa", User: "a@example.com", Model: "codex/gpt-5.4",
		Enabled: true, State: CodexStatePassed,
	}); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.syncAccountIsolation(context.Background()); err != nil {
		t.Fatal(err)
	}
	states, err = readCodexLoginStates(configDir)
	if err != nil {
		t.Fatal(err)
	}
	if !states["aaaaaaaaaaaaaaaa"].On || states["aaaaaaaaaaaaaaaa"].Paused {
		t.Fatalf("target not restored: %+v", states)
	}
	if states["bbbbbbbbbbbbbbbb"].On {
		t.Fatalf("fallback not restored: %+v", states)
	}
}

func TestCodexAccountIsolationRespectsExternalEdit(t *testing.T) {
	logins := []map[string]any{
		{"id": "aaaaaaaaaaaaaaaa", "agent": "codex", "user": "a@example.com", "on": true},
		{"id": "bbbbbbbbbbbbbbbb", "agent": "codex", "user": "b@example.com"},
	}
	store, ctrl, configDir := codexAccountFixtures(t, logins)
	if err := store.SaveCodexAccountTarget(&CodexAccountTarget{
		AccountID: "aaaaaaaaaaaaaaaa", User: "a@example.com", Model: "codex/gpt-5.4",
		Enabled: true, State: CodexStateIsolated, Isolated: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.syncAccountIsolation(context.Background()); err != nil {
		t.Fatal(err)
	}
	// The user turns the account back on by hand. The reconciler must not
	// fight that edit by disabling it again.
	states, err := readCodexLoginStates(configDir)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(codexLoginsPath(configDir))
	if err != nil {
		t.Fatal(err)
	}
	var rows []map[string]any
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row["id"] == "aaaaaaaaaaaaaaaa" {
			row["on"], row["paused"] = true, false
		}
	}
	raw, _ = json.Marshal(rows)
	if err := os.WriteFile(codexLoginsPath(configDir), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.syncAccountIsolation(context.Background()); err == nil {
		t.Fatalf("external edit was overwritten: %+v", states)
	}
}

func TestCodexAccountIsolationWithoutFallbackDisablesProvider(t *testing.T) {
	logins := []map[string]any{
		{"id": "aaaaaaaaaaaaaaaa", "agent": "codex", "user": "a@example.com", "on": true},
	}
	store, ctrl, configDir := codexAccountFixtures(t, logins)
	target := &CodexAccountTarget{
		AccountID: "aaaaaaaaaaaaaaaa", User: "a@example.com", Model: "codex/gpt-5.4",
		Enabled: true, State: CodexStateIsolated, Isolated: true,
	}
	if err := store.SaveCodexAccountTarget(target); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.syncAccountIsolation(context.Background()); err != nil {
		t.Fatal(err)
	}
	states, err := readCodexLoginStates(configDir)
	if err != nil {
		t.Fatal(err)
	}
	if states["aaaaaaaaaaaaaaaa"].On || !states["aaaaaaaaaaaaaaaa"].Paused {
		t.Fatalf("isolated account still available: %+v", states)
	}
	if !readCodexProviderOff(t, configDir) {
		t.Fatal("codex provider not switched off without a fallback")
	}
	controls, err := ctrl.loadControls()
	if err != nil {
		t.Fatal(err)
	}
	if ctl := controls.Accounts["aaaaaaaaaaaaaaaa"]; !ctl.Applied || ctl.FallbackID != "" {
		t.Fatalf("control without fallback = %+v", ctl)
	}
	// Recovery turns the account and the provider back on and retires the
	// fallback-less control.
	target.Isolated, target.State = false, CodexStatePassed
	if err := store.SaveCodexAccountTarget(target); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.syncAccountIsolation(context.Background()); err != nil {
		t.Fatal(err)
	}
	states, err = readCodexLoginStates(configDir)
	if err != nil {
		t.Fatal(err)
	}
	if !states["aaaaaaaaaaaaaaaa"].On || states["aaaaaaaaaaaaaaaa"].Paused {
		t.Fatalf("recovered account not available: %+v", states)
	}
	if readCodexProviderOff(t, configDir) {
		t.Fatal("codex provider left off after recovery")
	}
	controls, err = ctrl.loadControls()
	if err != nil {
		t.Fatal(err)
	}
	if len(controls.Accounts) != 0 {
		t.Fatalf("control kept after recovery: %+v", controls.Accounts)
	}
}

func TestCodexProviderOffPreservesEntryAndOriginalState(t *testing.T) {
	logins := []map[string]any{
		{"id": "aaaaaaaaaaaaaaaa", "agent": "codex", "user": "a@example.com", "on": true},
	}
	store, ctrl, configDir := codexAccountFixtures(t, logins)
	providersPath := filepath.Join(configDir, "providers.json")
	initial := `{
  "providers": [
    {"id": "codex", "name": "ChatGPT", "contexts": {"*": 512000}, "off": true, "offUntil": "2030-01-01T00:00:00Z"},
    {"id": "other", "name": "Other"}
  ],
  "order": ["codex", "other"]
}
`
	if err := os.WriteFile(providersPath, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}
	target := &CodexAccountTarget{
		AccountID: "aaaaaaaaaaaaaaaa", User: "a@example.com", Model: "codex/gpt-5.4",
		Enabled: true, State: CodexStateIsolated, Isolated: true,
	}
	if err := store.SaveCodexAccountTarget(target); err != nil {
		t.Fatal(err)
	}
	readRoot := func() map[string]any {
		t.Helper()
		raw, err := os.ReadFile(providersPath)
		if err != nil {
			t.Fatal(err)
		}
		var root map[string]any
		if err := json.Unmarshal(raw, &root); err != nil {
			t.Fatal(err)
		}
		return root
	}
	readCodex := func() map[string]any {
		t.Helper()
		root := readRoot()
		providers, _ := root["providers"].([]any)
		for _, raw := range providers {
			p, _ := raw.(map[string]any)
			if p["id"] == "codex" {
				return p
			}
		}
		t.Fatal("codex provider missing")
		return nil
	}
	if err := ctrl.syncAccountIsolation(context.Background()); err != nil {
		t.Fatal(err)
	}
	p := readCodex()
	if p["off"] != true {
		t.Fatalf("provider not off: %+v", p)
	}
	if _, ok := p["offUntil"]; ok {
		t.Fatalf("timed stop kept while Guard holds the provider off: %+v", p)
	}
	if p["name"] != "ChatGPT" {
		t.Fatalf("provider fields lost: %+v", p)
	}
	ctxs, _ := p["contexts"].(map[string]any)
	if ctxs["*"] != float64(512000) {
		t.Fatalf("provider contexts lost: %+v", p)
	}
	root := readRoot()
	providers, _ := root["providers"].([]any)
	if len(providers) != 2 {
		t.Fatalf("other providers lost: %+v", root)
	}
	pc, err := ctrl.loadProviderControl()
	if err != nil {
		t.Fatal(err)
	}
	if !pc.Off || !rawJSONBool(pc.OriginalOff) || rawJSONString(pc.OriginalOffUntil) != "2030-01-01T00:00:00Z" {
		t.Fatalf("provider baseline = %+v", pc)
	}
	// Recovery restores the provider's own off state and timer.
	target.Isolated, target.State = false, CodexStatePassed
	if err := store.SaveCodexAccountTarget(target); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.syncAccountIsolation(context.Background()); err != nil {
		t.Fatal(err)
	}
	p = readCodex()
	if p["off"] != true || p["offUntil"] != "2030-01-01T00:00:00Z" {
		t.Fatalf("provider baseline not restored: %+v", p)
	}
	if p["name"] != "ChatGPT" {
		t.Fatalf("provider fields lost after restore: %+v", p)
	}
	pc, err = ctrl.loadProviderControl()
	if err != nil {
		t.Fatal(err)
	}
	if pc.Off || len(pc.OriginalOff) != 0 || len(pc.OriginalOffUntil) != 0 {
		t.Fatalf("provider control not cleared: %+v", pc)
	}
}

func TestCodexProviderBaselineRawFieldsPreserved(t *testing.T) {
	logins := []map[string]any{
		{"id": "aaaaaaaaaaaaaaaa", "agent": "codex", "user": "a@example.com", "on": true},
	}
	store, ctrl, configDir := codexAccountFixtures(t, logins)
	providersPath := filepath.Join(configDir, "providers.json")
	initial := `{"providers":[{"id":"codex","name":"ChatGPT","off":false,"offUntil":null}]}`
	if err := os.WriteFile(providersPath, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}
	target := &CodexAccountTarget{
		AccountID: "aaaaaaaaaaaaaaaa", User: "a@example.com", Model: "codex/gpt-5.4",
		Enabled: true, State: CodexStateIsolated, Isolated: true,
	}
	if err := store.SaveCodexAccountTarget(target); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.syncAccountIsolation(context.Background()); err != nil {
		t.Fatal(err)
	}
	readCodex := func() map[string]any {
		t.Helper()
		raw, err := os.ReadFile(providersPath)
		if err != nil {
			t.Fatal(err)
		}
		var root struct {
			Providers []map[string]any `json:"providers"`
		}
		if err := json.Unmarshal(raw, &root); err != nil {
			t.Fatal(err)
		}
		for _, p := range root.Providers {
			if p["id"] == "codex" {
				return p
			}
		}
		t.Fatal("codex provider missing")
		return nil
	}
	p := readCodex()
	if p["off"] != true {
		t.Fatalf("provider not off: %+v", p)
	}
	if _, ok := p["offUntil"]; ok {
		t.Fatalf("offUntil kept while Guard holds the provider off: %+v", p)
	}
	target.Isolated, target.State = false, CodexStatePassed
	if err := store.SaveCodexAccountTarget(target); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.syncAccountIsolation(context.Background()); err != nil {
		t.Fatal(err)
	}
	p = readCodex()
	if v, ok := p["off"]; !ok || v != false {
		t.Fatalf("explicit off:false was not restored: %+v", p)
	}
	if v, ok := p["offUntil"]; !ok || v != nil {
		t.Fatalf("offUntil:null was not restored: %+v", p)
	}
}

func TestCodexProviderExternalEnableStopsManagement(t *testing.T) {
	logins := []map[string]any{
		{"id": "aaaaaaaaaaaaaaaa", "agent": "codex", "user": "a@example.com", "on": true},
	}
	store, ctrl, configDir := codexAccountFixtures(t, logins)
	target := &CodexAccountTarget{
		AccountID: "aaaaaaaaaaaaaaaa", User: "a@example.com", Model: "codex/gpt-5.4",
		Enabled: true, State: CodexStateIsolated, Isolated: true,
	}
	if err := store.SaveCodexAccountTarget(target); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.syncAccountIsolation(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !readCodexProviderOff(t, configDir) {
		t.Fatal("provider not off")
	}
	providersPath := filepath.Join(configDir, "providers.json")
	enabled := `{"providers":[{"id":"codex","name":"ChatGPT","off":false}]}`
	if err := os.WriteFile(providersPath, []byte(enabled), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.syncAccountIsolation(context.Background()); err == nil {
		t.Fatal("external provider enable was overwritten")
	}
	if readCodexProviderOff(t, configDir) {
		t.Fatal("external provider enable was reversed")
	}
	pc, err := ctrl.loadProviderControl()
	if err != nil {
		t.Fatal(err)
	}
	if !pc.Off {
		t.Fatal("provider conflict was forgotten while still isolated")
	}
	// Recovering the account respects the user's provider state and releases
	// the conflict without writing providers.json again.
	target.Isolated, target.State = false, CodexStatePassed
	if err := store.SaveCodexAccountTarget(target); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.syncAccountIsolation(context.Background()); err != nil {
		t.Fatal(err)
	}
	if readCodexProviderOff(t, configDir) {
		t.Fatal("recovery overwrote the user's enabled provider")
	}
	pc, err = ctrl.loadProviderControl()
	if err != nil {
		t.Fatal(err)
	}
	if pc.Off {
		t.Fatalf("ledger kept after external conflict recovery: %+v", pc)
	}
}

func TestCodexProviderMissingFileNotRecreated(t *testing.T) {
	logins := []map[string]any{
		{"id": "aaaaaaaaaaaaaaaa", "agent": "codex", "user": "a@example.com", "on": true},
	}
	store, ctrl, configDir := codexAccountFixtures(t, logins)
	target := &CodexAccountTarget{
		AccountID: "aaaaaaaaaaaaaaaa", User: "a@example.com", Model: "codex/gpt-5.4",
		Enabled: true, State: CodexStateIsolated, Isolated: true,
	}
	if err := store.SaveCodexAccountTarget(target); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.syncAccountIsolation(context.Background()); err != nil {
		t.Fatal(err)
	}
	providersPath := filepath.Join(configDir, "providers.json")
	if err := os.Remove(providersPath); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.syncAccountIsolation(context.Background()); err == nil {
		t.Fatal("deleted providers.json was not reported")
	}
	if _, err := os.Stat(providersPath); !os.IsNotExist(err) {
		t.Fatalf("deleted providers.json was recreated: %v", err)
	}
	target.Isolated, target.State = false, CodexStatePassed
	if err := store.SaveCodexAccountTarget(target); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.syncAccountIsolation(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(providersPath); !os.IsNotExist(err) {
		t.Fatalf("providers.json recreated on recovery: %v", err)
	}
	pc, err := ctrl.loadProviderControl()
	if err != nil {
		t.Fatal(err)
	}
	if pc.Off {
		t.Fatalf("provider ledger kept after missing file: %+v", pc)
	}
}

func TestCodexProviderExternalOffUntilEditStopsManagement(t *testing.T) {
	logins := []map[string]any{
		{"id": "aaaaaaaaaaaaaaaa", "agent": "codex", "user": "a@example.com", "on": true},
	}
	store, ctrl, configDir := codexAccountFixtures(t, logins)
	target := &CodexAccountTarget{
		AccountID: "aaaaaaaaaaaaaaaa", User: "a@example.com", Model: "codex/gpt-5.4",
		Enabled: true, State: CodexStateIsolated, Isolated: true,
	}
	if err := store.SaveCodexAccountTarget(target); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.syncAccountIsolation(context.Background()); err != nil {
		t.Fatal(err)
	}
	providersPath := filepath.Join(configDir, "providers.json")
	edited := `{"providers":[{"id":"codex","name":"ChatGPT","off":true,"offUntil":null}]}`
	if err := os.WriteFile(providersPath, []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.syncAccountIsolation(context.Background()); err == nil {
		t.Fatal("external offUntil edit was overwritten")
	}
	raw, err := os.ReadFile(providersPath)
	if err != nil {
		t.Fatal(err)
	}
	var root struct {
		Providers []map[string]any `json:"providers"`
	}
	if err := json.Unmarshal(raw, &root); err != nil {
		t.Fatal(err)
	}
	if len(root.Providers) != 1 {
		t.Fatalf("providers after conflict = %+v", root.Providers)
	}
	if v, ok := root.Providers[0]["offUntil"]; !ok || v != nil {
		t.Fatalf("external offUntil edit was rewritten: %+v", root.Providers[0])
	}
	if root.Providers[0]["off"] != true {
		t.Fatalf("provider off changed: %+v", root.Providers[0])
	}
	// Restoring the managed shape clears the conflict without writing.
	if err := os.WriteFile(providersPath, []byte(`{"providers":[{"id":"codex","name":"ChatGPT","off":true}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.syncAccountIsolation(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !readCodexProviderOff(t, configDir) {
		t.Fatal("provider not off after conflict resolved")
	}
}

func TestCodexLapsedIsolatedAccountDoesNotTurnProviderOff(t *testing.T) {
	logins := []map[string]any{
		{"id": "aaaaaaaaaaaaaaaa", "agent": "codex", "user": "a@example.com", "on": true, "lapsed": "sign-in required"},
	}
	store, ctrl, configDir := codexAccountFixtures(t, logins)
	if err := store.SaveCodexAccountTarget(&CodexAccountTarget{
		AccountID: "aaaaaaaaaaaaaaaa", User: "a@example.com", Model: "codex/gpt-5.4",
		Enabled: true, State: CodexStateIsolated, Isolated: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.syncAccountIsolation(context.Background()); err != nil {
		t.Fatal(err)
	}
	if readCodexProviderOff(t, configDir) {
		t.Fatal("lapsed isolated account was treated as a usable account needing provider off")
	}
}

func TestCodexProviderTemporaryOpenCrashRecovery(t *testing.T) {
	logins := []map[string]any{
		{"id": "aaaaaaaaaaaaaaaa", "agent": "codex", "user": "a@example.com", "on": true},
	}
	store, ctrl, configDir := codexAccountFixtures(t, logins)
	target := &CodexAccountTarget{
		AccountID: "aaaaaaaaaaaaaaaa", User: "a@example.com", Model: "codex/gpt-5.4",
		Enabled: true, State: CodexStateIsolated, Isolated: true,
	}
	if err := store.SaveCodexAccountTarget(target); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.syncAccountIsolation(context.Background()); err != nil {
		t.Fatal(err)
	}
	providersPath := filepath.Join(configDir, "providers.json")
	// Crash after the ledger recorded TemporaryOn but before the provider
	// opened: reconciliation clears the marker and keeps the provider off.
	pc, err := ctrl.loadProviderControl()
	if err != nil {
		t.Fatal(err)
	}
	pc.TemporaryOn = true
	if err := ctrl.saveProviderControl(pc); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.syncAccountIsolation(context.Background()); err != nil {
		t.Fatal(err)
	}
	pc, err = ctrl.loadProviderControl()
	if err != nil {
		t.Fatal(err)
	}
	if pc.TemporaryOn || !pc.Off || !readCodexProviderOff(t, configDir) {
		t.Fatalf("crash before provider open not recovered: %+v", pc)
	}
	// Crash after saving a pending claim but before the file write: the
	// baseline is still in providers.json, so reconciliation completes it.
	pc.Applied = false
	if err := ctrl.saveProviderControl(pc); err != nil {
		t.Fatal(err)
	}
	baseline := `{"providers":[{"id":"codex","name":"ChatGPT"}]}`
	if err := os.WriteFile(providersPath, []byte(baseline), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.syncAccountIsolation(context.Background()); err != nil {
		t.Fatal(err)
	}
	pc, err = ctrl.loadProviderControl()
	if err != nil {
		t.Fatal(err)
	}
	if !pc.Applied || !readCodexProviderOff(t, configDir) {
		t.Fatalf("pending claim before write not completed: %+v", pc)
	}
	// Crash after the file write but before Applied was persisted.
	pc.Applied = false
	if err := ctrl.saveProviderControl(pc); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.syncAccountIsolation(context.Background()); err != nil {
		t.Fatal(err)
	}
	pc, err = ctrl.loadProviderControl()
	if err != nil {
		t.Fatal(err)
	}
	if !pc.Applied || !pc.Off || !readCodexProviderOff(t, configDir) {
		t.Fatalf("pending claim after write not marked applied: %+v", pc)
	}
	// Crash after the provider was temporarily opened: reconciliation
	// closes it again and clears TemporaryOn.
	pc.TemporaryOn = true
	if err := ctrl.saveProviderControl(pc); err != nil {
		t.Fatal(err)
	}
	opened := `{"providers":[{"id":"codex","name":"ChatGPT"}]}`
	if err := os.WriteFile(providersPath, []byte(opened), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.syncAccountIsolation(context.Background()); err != nil {
		t.Fatal(err)
	}
	pc, err = ctrl.loadProviderControl()
	if err != nil {
		t.Fatal(err)
	}
	if pc.TemporaryOn || !readCodexProviderOff(t, configDir) {
		t.Fatalf("crash after provider open not recovered: %+v", pc)
	}
	states, err := readCodexLoginStates(configDir)
	if err != nil {
		t.Fatal(err)
	}
	if states["aaaaaaaaaaaaaaaa"].On || !states["aaaaaaaaaaaaaaaa"].Paused {
		t.Fatalf("isolated account left available: %+v", states)
	}
}

func TestCodexIsolationAcrossAllAccountsTurnsProviderOff(t *testing.T) {
	logins := []map[string]any{
		{"id": "aaaaaaaaaaaaaaaa", "agent": "codex", "user": "a@example.com", "on": true},
		{"id": "bbbbbbbbbbbbbbbb", "agent": "codex", "user": "b@example.com", "on": true},
	}
	store, ctrl, configDir := codexAccountFixtures(t, logins)
	saveTarget := func(id, user string, isolated bool) {
		t.Helper()
		state := CodexStateIsolated
		if !isolated {
			state = CodexStatePassed
		}
		if err := store.SaveCodexAccountTarget(&CodexAccountTarget{
			AccountID: id, User: user, Model: "codex/gpt-5.4",
			Enabled: true, State: state, Isolated: isolated,
		}); err != nil {
			t.Fatal(err)
		}
	}
	saveTarget("aaaaaaaaaaaaaaaa", "a@example.com", true)
	if err := ctrl.syncAccountIsolation(context.Background()); err != nil {
		t.Fatal(err)
	}
	if readCodexProviderOff(t, configDir) {
		t.Fatal("provider turned off while B can still take traffic")
	}
	// B, the last fallback, is isolated too. Both accounts go off, and the
	// provider itself stops serving the remaining active Codex sign-in.
	saveTarget("bbbbbbbbbbbbbbbb", "b@example.com", true)
	if err := ctrl.syncAccountIsolation(context.Background()); err != nil {
		t.Fatal(err)
	}
	states, err := readCodexLoginStates(configDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"aaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbb"} {
		if states[id].On || !states[id].Paused {
			t.Fatalf("%s still available: %+v", id, states[id])
		}
	}
	if !readCodexProviderOff(t, configDir) {
		t.Fatal("provider left on when every account is isolated")
	}
	controls, err := ctrl.loadControls()
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"aaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbb"} {
		ctl := controls.Accounts[id]
		if !ctl.Applied || ctl.FallbackID != "" {
			t.Fatalf("%s control = %+v", id, ctl)
		}
	}
	// B recovers while A stays isolated: provider returns and A moves onto B.
	saveTarget("bbbbbbbbbbbbbbbb", "b@example.com", false)
	if err := ctrl.syncAccountIsolation(context.Background()); err != nil {
		t.Fatal(err)
	}
	states, err = readCodexLoginStates(configDir)
	if err != nil {
		t.Fatal(err)
	}
	if !states["bbbbbbbbbbbbbbbb"].On || states["bbbbbbbbbbbbbbbb"].Paused {
		t.Fatalf("recovered fallback not available: %+v", states["bbbbbbbbbbbbbbbb"])
	}
	if states["aaaaaaaaaaaaaaaa"].On || !states["aaaaaaaaaaaaaaaa"].Paused {
		t.Fatalf("isolated account left available: %+v", states["aaaaaaaaaaaaaaaa"])
	}
	if readCodexProviderOff(t, configDir) {
		t.Fatal("provider still off after one account recovered")
	}
	controls, err = ctrl.loadControls()
	if err != nil {
		t.Fatal(err)
	}
	if ctl := controls.Accounts["aaaaaaaaaaaaaaaa"]; !ctl.Applied || ctl.FallbackID != "bbbbbbbbbbbbbbbb" {
		t.Fatalf("isolated account did not move to recovered fallback: %+v", ctl)
	}
	if _, ok := controls.Accounts["bbbbbbbbbbbbbbbb"]; ok {
		t.Fatalf("recovered account kept a control: %+v", controls.Accounts)
	}
}

func TestCodexProviderOffStopsAfterExternalAccountEnable(t *testing.T) {
	logins := []map[string]any{
		{"id": "aaaaaaaaaaaaaaaa", "agent": "codex", "user": "a@example.com", "on": true},
	}
	store, ctrl, configDir := codexAccountFixtures(t, logins)
	if err := store.SaveCodexAccountTarget(&CodexAccountTarget{
		AccountID: "aaaaaaaaaaaaaaaa", User: "a@example.com", Model: "codex/gpt-5.4",
		Enabled: true, State: CodexStateIsolated, Isolated: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.syncAccountIsolation(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !readCodexProviderOff(t, configDir) {
		t.Fatal("provider not off for the isolated account")
	}
	raw, err := os.ReadFile(codexLoginsPath(configDir))
	if err != nil {
		t.Fatal(err)
	}
	var rows []map[string]any
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row["id"] == "aaaaaaaaaaaaaaaa" {
			row["on"], row["paused"] = true, false
		}
	}
	raw, _ = json.Marshal(rows)
	if err := os.WriteFile(codexLoginsPath(configDir), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.syncAccountIsolation(context.Background()); err == nil {
		t.Fatal("manual account enable was accepted while isolated")
	}
	states, err := readCodexLoginStates(configDir)
	if err != nil {
		t.Fatal(err)
	}
	if !states["aaaaaaaaaaaaaaaa"].On || states["aaaaaaaaaaaaaaaa"].Paused {
		t.Fatalf("manual enable overwritten: %+v", states["aaaaaaaaaaaaaaaa"])
	}
	if readCodexProviderOff(t, configDir) {
		t.Fatal("provider stayed off after the account was enabled by hand")
	}
}

func TestCodexAccountControlsSurviveRestartDuringProbe(t *testing.T) {
	logins := []map[string]any{
		{"id": "aaaaaaaaaaaaaaaa", "agent": "codex", "user": "a@example.com", "on": true},
		{"id": "bbbbbbbbbbbbbbbb", "agent": "codex", "user": "b@example.com"},
	}
	store, ctrl, configDir := codexAccountFixtures(t, logins)
	if err := store.SaveCodexAccountTarget(&CodexAccountTarget{
		AccountID: "aaaaaaaaaaaaaaaa", User: "a@example.com", Model: "codex/gpt-5.4",
		Enabled: true, State: CodexStateIsolated, Isolated: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.syncAccountIsolation(context.Background()); err != nil {
		t.Fatal(err)
	}
	controls, err := ctrl.loadControls()
	if err != nil {
		t.Fatal(err)
	}
	ctl := controls.Accounts["aaaaaaaaaaaaaaaa"]
	ctl.Probing, ctl.Applied = true, true
	controls.Accounts["aaaaaaaaaaaaaaaa"] = ctl
	if err := ctrl.saveControls(&controls); err != nil {
		t.Fatal(err)
	}
	// Simulate the process dying while the account is enabled for a retest.
	raw, _ := os.ReadFile(codexLoginsPath(configDir))
	var rows []map[string]any
	_ = json.Unmarshal(raw, &rows)
	for _, row := range rows {
		if row["id"] == "aaaaaaaaaaaaaaaa" {
			row["on"], row["paused"] = true, false
		}
	}
	raw, _ = json.Marshal(rows)
	if err := os.WriteFile(codexLoginsPath(configDir), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.syncAccountIsolation(context.Background()); err != nil {
		t.Fatal(err)
	}
	states, err := readCodexLoginStates(configDir)
	if err != nil {
		t.Fatal(err)
	}
	if states["aaaaaaaaaaaaaaaa"].On || !states["aaaaaaaaaaaaaaaa"].Paused {
		t.Fatalf("interrupted probe left account enabled: %+v", states)
	}
	controls, _ = ctrl.loadControls()
	if controls.Accounts["aaaaaaaaaaaaaaaa"].Probing {
		t.Fatal("interrupted probe marker not cleared")
	}
}

func TestCodexEndProbeDoesNotUndoRecovery(t *testing.T) {
	logins := []map[string]any{
		{"id": "aaaaaaaaaaaaaaaa", "agent": "codex", "user": "a@example.com", "on": true},
		{"id": "bbbbbbbbbbbbbbbb", "agent": "codex", "user": "b@example.com"},
	}
	store, ctrl, configDir := codexAccountFixtures(t, logins)
	target := &CodexAccountTarget{
		AccountID: "aaaaaaaaaaaaaaaa", User: "a@example.com", Model: "codex/gpt-5.4",
		Enabled: true, State: CodexStateIsolated, Isolated: true,
	}
	if err := store.SaveCodexAccountTarget(target); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.syncAccountIsolation(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := ctrl.beginProbe(context.Background(), target); err != nil {
		t.Fatal(err)
	}
	// A manual recovery wins while the request is in flight.
	target.Isolated, target.State = false, CodexStatePassed
	if err := store.SaveCodexAccountTarget(target); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.endProbe(context.Background(), target, true); err != nil {
		t.Fatal(err)
	}
	states, err := readCodexLoginStates(configDir)
	if err != nil {
		t.Fatal(err)
	}
	if !states["aaaaaaaaaaaaaaaa"].On || states["aaaaaaaaaaaaaaaa"].Paused {
		t.Fatalf("cleanup undid recovery: %+v", states)
	}
}

func TestCodexAccountVerificationRequiresFallback(t *testing.T) {
	logins := []map[string]any{
		{"id": "aaaaaaaaaaaaaaaa", "agent": "codex", "user": "a@example.com", "on": true},
		{"id": "bbbbbbbbbbbbbbbb", "agent": "codex", "user": "b@example.com"},
	}
	store, ctrl, configDir := codexAccountFixtures(t, logins)
	if err := store.SaveCodexAccountTarget(&CodexAccountTarget{
		AccountID: "aaaaaaaaaaaaaaaa", User: "a@example.com", Model: "codex/gpt-5.4",
		Enabled: true, State: CodexStateIsolated, Isolated: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.syncAccountIsolation(context.Background()); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(codexLoginsPath(configDir))
	var rows []map[string]any
	_ = json.Unmarshal(raw, &rows)
	for _, row := range rows {
		if row["id"] == "bbbbbbbbbbbbbbbb" {
			row["on"] = false
		}
	}
	raw, _ = json.Marshal(rows)
	if err := os.WriteFile(codexLoginsPath(configDir), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.syncAccountIsolation(context.Background()); err == nil {
		t.Fatal("disabled fallback was accepted")
	}
	if readCodexProviderOff(t, configDir) {
		t.Fatal("provider turned off while a non-isolated account exists")
	}
}

func TestCodexRosterUpdatePreservesProbeState(t *testing.T) {
	logins := []map[string]any{
		{"id": "aaaaaaaaaaaaaaaa", "agent": "codex", "user": "renamed@example.com"},
	}
	store, ctrl, _ := codexAccountFixtures(t, logins)
	if err := store.SaveCodexAccountTarget(&CodexAccountTarget{
		AccountID: "aaaaaaaaaaaaaaaa", User: "a@example.com", Model: "codex/gpt-5.4",
		Enabled: true, State: CodexStateChecking, Isolated: true, FailStreak: 2,
	}); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.syncRoster(); err != nil {
		t.Fatal(err)
	}
	target, err := store.CodexAccountTarget("aaaaaaaaaaaaaaaa")
	if err != nil {
		t.Fatal(err)
	}
	if target.State != CodexStateChecking || !target.Isolated || target.FailStreak != 2 {
		t.Fatalf("roster overwrote probe state: %+v", target)
	}
	if target.User != "renamed@example.com" {
		t.Fatalf("roster user not updated: %+v", target)
	}
}

func TestCodexLastAccountStillProbesWithProviderOff(t *testing.T) {
	gw := &codexFakeGateway{answer: "最少需要取出 21 个糖果。"}
	server := httptest.NewServer(http.HandlerFunc(gw.handler))
	defer server.Close()
	logins := []map[string]any{
		{"id": "aaaaaaaaaaaaaaaa", "agent": "codex", "user": "a@example.com", "on": true},
	}
	store, ctrl, configDir := codexAccountFixtures(t, logins)
	cfg, _ := store.LoadConfig()
	cfg.GatewayURL, cfg.GatewayKey = server.URL, "test-key"
	cfg.TimingPolicy = TimingPolicy{NormalMin: 30, ErrorRetryMin: 1, IsolationFirstMin: 30, IsolationLaterMin: 30, RecoveryConfirmMin: 1, UnavailableMin: 5}
	if err := store.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if err := store.SavePrompt(&Prompt{
		ID: "candy", Name: "糖果", Text: "需要多少糖果？", Grader: GraderNumber, Expect: "21", Automatic: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveCodexAccountTarget(&CodexAccountTarget{
		AccountID: "aaaaaaaaaaaaaaaa", User: "a@example.com", Model: "codex/gpt-5.4",
		Enabled: true, State: CodexStateIsolated, Isolated: true, NextCheckAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.syncAccountIsolation(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !readCodexProviderOff(t, configDir) {
		t.Fatal("codex provider not off before the retest")
	}
	gw.onRequest = func() error {
		states, err := readCodexLoginStates(configDir)
		if err != nil {
			return err
		}
		if !states["aaaaaaaaaaaaaaaa"].On || states["aaaaaaaaaaaaaaaa"].Paused {
			return errors.New("retest did not enable the isolated account")
		}
		raw, err := os.ReadFile(filepath.Join(configDir, "providers.json"))
		if err != nil {
			return err
		}
		var root struct {
			Providers []struct {
				ID  string `json:"id"`
				Off bool   `json:"off"`
			} `json:"providers"`
		}
		if err := json.Unmarshal(raw, &root); err != nil {
			return err
		}
		for _, p := range root.Providers {
			if p.ID == "codex" && p.Off {
				return errors.New("codex provider stayed off during the retest")
			}
		}
		return nil
	}
	if err := ctrl.runProbe(context.Background(), "aaaaaaaaaaaaaaaa", true); err != nil {
		t.Fatal(err)
	}
	gw.mu.Lock()
	requestErr := gw.requestErr
	gw.mu.Unlock()
	if requestErr != nil {
		t.Fatal(requestErr)
	}
	target, err := store.CodexAccountTarget("aaaaaaaaaaaaaaaa")
	if err != nil {
		t.Fatal(err)
	}
	if target.Isolated || target.State != CodexStatePassed {
		t.Fatalf("last account stayed stuck: %+v", target)
	}
	states, err := readCodexLoginStates(configDir)
	if err != nil {
		t.Fatal(err)
	}
	if !states["aaaaaaaaaaaaaaaa"].On || states["aaaaaaaaaaaaaaaa"].Paused {
		t.Fatalf("account not restored after passed retest: %+v", states)
	}
	if readCodexProviderOff(t, configDir) {
		t.Fatal("codex provider left off after passed retest")
	}
}

func TestCodexLastAccountFailedRetestSwitchesProviderOff(t *testing.T) {
	gw := &codexFakeGateway{answer: "我认为需要取出 35 个糖果。"}
	server := httptest.NewServer(http.HandlerFunc(gw.handler))
	defer server.Close()
	logins := []map[string]any{
		{"id": "aaaaaaaaaaaaaaaa", "agent": "codex", "user": "a@example.com", "on": true},
	}
	store, ctrl, configDir := codexAccountFixtures(t, logins)
	cfg, _ := store.LoadConfig()
	cfg.GatewayURL, cfg.GatewayKey = server.URL, "test-key"
	cfg.TimingPolicy = TimingPolicy{NormalMin: 30, ErrorRetryMin: 1, IsolationFirstMin: 30, IsolationLaterMin: 30, RecoveryConfirmMin: 1, UnavailableMin: 5}
	if err := store.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if err := store.SavePrompt(&Prompt{
		ID: "candy", Name: "糖果", Text: "需要多少糖果？", Grader: GraderNumber, Expect: "21", Automatic: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveCodexAccountTarget(&CodexAccountTarget{
		AccountID: "aaaaaaaaaaaaaaaa", User: "a@example.com", Model: "codex/gpt-5.4",
		Enabled: true, State: CodexStateIsolated, Isolated: true, NextCheckAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.syncAccountIsolation(context.Background()); err != nil {
		t.Fatal(err)
	}
	gw.onRequest = func() error {
		raw, err := os.ReadFile(filepath.Join(configDir, "providers.json"))
		if err != nil {
			return err
		}
		var root struct {
			Providers []struct {
				ID  string `json:"id"`
				Off bool   `json:"off"`
			} `json:"providers"`
		}
		if err := json.Unmarshal(raw, &root); err != nil {
			return err
		}
		for _, p := range root.Providers {
			if p.ID == "codex" && p.Off {
				return errors.New("codex provider stayed off during the retest")
			}
		}
		return nil
	}
	if err := ctrl.runProbe(context.Background(), "aaaaaaaaaaaaaaaa", true); err != nil {
		t.Fatal(err)
	}
	gw.mu.Lock()
	requestErr := gw.requestErr
	gw.mu.Unlock()
	if requestErr != nil {
		t.Fatal(requestErr)
	}
	target, err := store.CodexAccountTarget("aaaaaaaaaaaaaaaa")
	if err != nil {
		t.Fatal(err)
	}
	if !target.Isolated || target.State != CodexStateIsolated {
		t.Fatalf("failed retest cleared isolation: %+v", target)
	}
	states, err := readCodexLoginStates(configDir)
	if err != nil {
		t.Fatal(err)
	}
	if states["aaaaaaaaaaaaaaaa"].On || !states["aaaaaaaaaaaaaaaa"].Paused {
		t.Fatalf("failed retest left the account available: %+v", states)
	}
	if !readCodexProviderOff(t, configDir) {
		t.Fatal("codex provider left on after failed retest")
	}
}

func TestCodexLoginWriteRejectsStaleExpectation(t *testing.T) {
	logins := []map[string]any{
		{"id": "aaaaaaaaaaaaaaaa", "agent": "codex", "user": "a@example.com", "on": true},
	}
	_, ctrl, configDir := codexAccountFixtures(t, logins)
	err := ctrl.updateLogins(context.Background(), []codexLoginChange{{
		ID: "aaaaaaaaaaaaaaaa", User: "a@example.com",
		On: false, Paused: true, Check: true, FromOn: false, FromPaused: true,
	}})
	if err == nil {
		t.Fatal("stale expected state was written")
	}
	states, _ := readCodexLoginStates(configDir)
	if !states["aaaaaaaaaaaaaaaa"].On {
		t.Fatalf("stale write changed the account: %+v", states)
	}
}

func TestCodexProbeCleanupKeepsFallbackJournalOnFailure(t *testing.T) {
	logins := []map[string]any{
		{"id": "aaaaaaaaaaaaaaaa", "agent": "codex", "user": "a@example.com", "on": true},
		{"id": "bbbbbbbbbbbbbbbb", "agent": "codex", "user": "b@example.com"},
	}
	store, ctrl, configDir := codexAccountFixtures(t, logins)
	target := &CodexAccountTarget{
		AccountID: "aaaaaaaaaaaaaaaa", User: "a@example.com", Model: "codex/gpt-5.4",
		Enabled: true, State: CodexStateIsolated, Isolated: true,
	}
	if err := store.SaveCodexAccountTarget(target); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.syncAccountIsolation(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := ctrl.beginProbe(context.Background(), target); err != nil {
		t.Fatal(err)
	}
	path := codexLoginsPath(configDir)
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.endProbe(context.Background(), target, true); err == nil {
		t.Fatal("cleanup unexpectedly wrote a wide-permission file")
	}
	controls, err := ctrl.loadControls()
	if err != nil {
		t.Fatal(err)
	}
	ctl, ok := controls.Accounts["aaaaaaaaaaaaaaaa"]
	if !ok || ctl.FallbackID != "bbbbbbbbbbbbbbbb" || ctl.Probing || ctl.Applied {
		t.Fatalf("fallback journal lost: %+v", ctl)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.syncAccountIsolation(context.Background()); err != nil {
		t.Fatal(err)
	}
	states, err := readCodexLoginStates(configDir)
	if err != nil {
		t.Fatal(err)
	}
	if states["aaaaaaaaaaaaaaaa"].On || !states["bbbbbbbbbbbbbbbb"].On {
		t.Fatalf("retry did not reapply isolation: %+v", states)
	}
}

func TestCodexSharedFallbackRestoredAfterLastOwner(t *testing.T) {
	logins := []map[string]any{
		{"id": "aaaaaaaaaaaaaaaa", "agent": "codex", "user": "a@example.com", "on": true},
		{"id": "bbbbbbbbbbbbbbbb", "agent": "codex", "user": "b@example.com"},
		{"id": "cccccccccccccccc", "agent": "codex", "user": "c@example.com"},
	}
	store, ctrl, configDir := codexAccountFixtures(t, logins)
	for _, id := range []string{"aaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbb"} {
		user := map[string]string{"aaaaaaaaaaaaaaaa": "a@example.com", "bbbbbbbbbbbbbbbb": "b@example.com"}[id]
		if err := store.SaveCodexAccountTarget(&CodexAccountTarget{
			AccountID: id, User: user, Model: "codex/gpt-5.4",
			Enabled: true, State: CodexStateIsolated, Isolated: true,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := ctrl.syncAccountIsolation(context.Background()); err != nil {
		t.Fatal(err)
	}
	controls, err := ctrl.loadControls()
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"aaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbb"} {
		if controls.Accounts[id].FallbackID != "cccccccccccccccc" {
			t.Fatalf("%s fallback = %+v", id, controls.Accounts[id])
		}
	}
	// Recover A; B still depends on C.
	target, _ := store.CodexAccountTarget("aaaaaaaaaaaaaaaa")
	target.Isolated, target.State = false, CodexStatePassed
	if err := store.SaveCodexAccountTarget(target); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.syncAccountIsolation(context.Background()); err != nil {
		t.Fatal(err)
	}
	states, _ := readCodexLoginStates(configDir)
	if !states["cccccccccccccccc"].On {
		t.Fatalf("shared fallback restored too early: %+v", states)
	}
	// Recover B; now C can return to its original disabled state.
	target, _ = store.CodexAccountTarget("bbbbbbbbbbbbbbbb")
	target.Isolated, target.State = false, CodexStatePassed
	if err := store.SaveCodexAccountTarget(target); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.syncAccountIsolation(context.Background()); err != nil {
		t.Fatal(err)
	}
	states, _ = readCodexLoginStates(configDir)
	if states["cccccccccccccccc"].On {
		t.Fatalf("shared fallback not restored: %+v", states)
	}
}

func TestCodexIsolationRebindsFallbackAfterItIsIsolated(t *testing.T) {
	logins := []map[string]any{
		{"id": "aaaaaaaaaaaaaaaa", "agent": "codex", "user": "a@example.com", "on": true},
		{"id": "bbbbbbbbbbbbbbbb", "agent": "codex", "user": "b@example.com", "on": true},
		{"id": "cccccccccccccccc", "agent": "codex", "user": "c@example.com"},
	}
	store, ctrl, configDir := codexAccountFixtures(t, logins)
	saveTarget := func(id, user string, isolated bool) {
		t.Helper()
		state := CodexStateIsolated
		if !isolated {
			state = CodexStatePassed
		}
		if err := store.SaveCodexAccountTarget(&CodexAccountTarget{
			AccountID: id, User: user, Model: "codex/gpt-5.4",
			Enabled: true, State: state, Isolated: isolated,
		}); err != nil {
			t.Fatal(err)
		}
	}
	saveTarget("aaaaaaaaaaaaaaaa", "a@example.com", true)
	if err := ctrl.syncAccountIsolation(context.Background()); err != nil {
		t.Fatal(err)
	}
	controls, err := ctrl.loadControls()
	if err != nil {
		t.Fatal(err)
	}
	if controls.Accounts["aaaaaaaaaaaaaaaa"].FallbackID != "bbbbbbbbbbbbbbbb" {
		t.Fatalf("first fallback = %+v", controls.Accounts["aaaaaaaaaaaaaaaa"])
	}
	// The first fallback fails and becomes isolated while the first account
	// still depends on it. Reconciliation must move both to C.
	saveTarget("bbbbbbbbbbbbbbbb", "b@example.com", true)
	if err := ctrl.syncAccountIsolation(context.Background()); err != nil {
		t.Fatal(err)
	}
	controls, err = ctrl.loadControls()
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"aaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbb"} {
		if got := controls.Accounts[id].FallbackID; got != "cccccccccccccccc" {
			t.Fatalf("%s fallback = %q, want c", id, got)
		}
	}
	states, err := readCodexLoginStates(configDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"aaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbb"} {
		if states[id].On || !states[id].Paused {
			t.Fatalf("%s still available: %+v", id, states[id])
		}
	}
	if !states["cccccccccccccccc"].On || states["cccccccccccccccc"].Paused {
		t.Fatalf("new fallback not enabled: %+v", states)
	}
	// Recovering both isolated accounts restores C's original disabled state.
	users := map[string]string{"aaaaaaaaaaaaaaaa": "a@example.com", "bbbbbbbbbbbbbbbb": "b@example.com"}
	for id, user := range users {
		saveTarget(id, user, false)
	}
	if err := ctrl.syncAccountIsolation(context.Background()); err != nil {
		t.Fatal(err)
	}
	states, err = readCodexLoginStates(configDir)
	if err != nil {
		t.Fatal(err)
	}
	if states["cccccccccccccccc"].On {
		t.Fatalf("fallback not restored: %+v", states)
	}
}

func TestCodexIsolationKeepsExternalReenableWithStaleFallback(t *testing.T) {
	logins := []map[string]any{
		{"id": "aaaaaaaaaaaaaaaa", "agent": "codex", "user": "a@example.com", "on": true},
		{"id": "bbbbbbbbbbbbbbbb", "agent": "codex", "user": "b@example.com", "on": true},
		{"id": "cccccccccccccccc", "agent": "codex", "user": "c@example.com"},
	}
	store, ctrl, configDir := codexAccountFixtures(t, logins)
	for id, user := range map[string]string{"aaaaaaaaaaaaaaaa": "a@example.com", "bbbbbbbbbbbbbbbb": "b@example.com"} {
		if err := store.SaveCodexAccountTarget(&CodexAccountTarget{
			AccountID: id, User: user, Model: "codex/gpt-5.4",
			Enabled: true, State: CodexStateIsolated, Isolated: true,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := ctrl.syncAccountIsolation(context.Background()); err != nil {
		t.Fatal(err)
	}
	// The fallback itself becomes isolated, then the user manually turns the
	// first target back on. Reconciliation must report the edit, not disable
	// it again while rebinding the fallback.
	raw, err := os.ReadFile(codexLoginsPath(configDir))
	if err != nil {
		t.Fatal(err)
	}
	var rows []map[string]any
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		switch row["id"] {
		case "aaaaaaaaaaaaaaaa":
			row["on"], row["paused"] = true, false
		case "bbbbbbbbbbbbbbbb":
			row["on"], row["paused"] = false, true
		}
	}
	raw, _ = json.Marshal(rows)
	if err := os.WriteFile(codexLoginsPath(configDir), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.syncAccountIsolation(context.Background()); err == nil {
		t.Fatal("manual re-enable was accepted")
	}
	states, err := readCodexLoginStates(configDir)
	if err != nil {
		t.Fatal(err)
	}
	if !states["aaaaaaaaaaaaaaaa"].On || states["aaaaaaaaaaaaaaaa"].Paused {
		t.Fatalf("manual re-enable overwritten: %+v", states["aaaaaaaaaaaaaaaa"])
	}
}

func TestCodexProbeResultDiscardsAfterManualRecovery(t *testing.T) {
	logins := []map[string]any{
		{"id": "aaaaaaaaaaaaaaaa", "agent": "codex", "user": "a@example.com", "on": true},
	}
	store, _, _ := codexAccountFixtures(t, logins)
	target := &CodexAccountTarget{
		AccountID: "aaaaaaaaaaaaaaaa", User: "a@example.com", Model: "codex/gpt-5.4",
		Enabled: true, State: CodexStateChecking,
	}
	if err := store.SaveCodexAccountTarget(target); err != nil {
		t.Fatal(err)
	}
	recovered := *target
	recovered.State, recovered.Reason = CodexStatePassed, "手动恢复"
	if err := store.SaveCodexAccountTarget(&recovered); err != nil {
		t.Fatal(err)
	}
	stale := *target
	stale.State, stale.Isolated, stale.Reason = CodexStateIsolated, true, "stale"
	committed, err := store.SaveCodexAccountProbeResult(&stale, target.Model)
	if err != nil {
		t.Fatal(err)
	}
	if committed {
		t.Fatal("stale probe result committed after manual recovery")
	}
	got, _ := store.CodexAccountTarget(target.AccountID)
	if got.State != CodexStatePassed || got.Isolated || got.Reason != "手动恢复" {
		t.Fatalf("manual recovery overwritten: %+v", got)
	}
}

func TestCodexProbeStartDiscardsAfterManualRecovery(t *testing.T) {
	logins := []map[string]any{
		{"id": "aaaaaaaaaaaaaaaa", "agent": "codex", "user": "a@example.com", "on": true},
	}
	store, _, _ := codexAccountFixtures(t, logins)
	observed := &CodexAccountTarget{
		AccountID: "aaaaaaaaaaaaaaaa", User: "a@example.com", Model: "codex/gpt-5.4",
		Enabled: true, State: CodexStateIsolated, Isolated: true,
		CheckedAt: time.Unix(1700000000, 0).UTC(),
	}
	if err := store.SaveCodexAccountTarget(observed); err != nil {
		t.Fatal(err)
	}
	// A manual recovery saves its own state while the probe is being prepared.
	recovered := *observed
	recovered.State, recovered.Isolated, recovered.Reason = CodexStatePassed, false, "已手动解除隔离"
	recovered.CheckedAt = observed.CheckedAt.Add(time.Minute)
	if err := store.SaveCodexAccountTarget(&recovered); err != nil {
		t.Fatal(err)
	}
	started, err := store.MarkCodexAccountChecking(observed.AccountID, observed.Model,
		"账号检测进行中，等待模型响应…", observed.State, observed.CheckedAt)
	if err != nil {
		t.Fatal(err)
	}
	if started {
		t.Fatal("stale probe start overwrote a manual recovery")
	}
	got, err := store.CodexAccountTarget(observed.AccountID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != CodexStatePassed || got.Isolated || got.Reason != "已手动解除隔离" {
		t.Fatalf("manual recovery overwritten: %+v", got)
	}
	// The state the recovery leaves behind still claims the next probe.
	started, err = store.MarkCodexAccountChecking(observed.AccountID, observed.Model,
		"账号检测进行中，等待模型响应…", got.State, got.CheckedAt)
	if err != nil {
		t.Fatal(err)
	}
	if !started {
		t.Fatal("recovered target could not start a probe")
	}
}

func TestCodexRecoveryWithRemovedFallbackRetiresControl(t *testing.T) {
	logins := []map[string]any{
		{"id": "aaaaaaaaaaaaaaaa", "agent": "codex", "user": "a@example.com", "on": true},
		{"id": "bbbbbbbbbbbbbbbb", "agent": "codex", "user": "b@example.com"},
	}
	store, ctrl, configDir := codexAccountFixtures(t, logins)
	target := &CodexAccountTarget{
		AccountID: "aaaaaaaaaaaaaaaa", User: "a@example.com", Model: "codex/gpt-5.4",
		Enabled: true, State: CodexStateIsolated, Isolated: true,
	}
	if err := store.SaveCodexAccountTarget(target); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.syncAccountIsolation(context.Background()); err != nil {
		t.Fatal(err)
	}
	// The fallback disappears from Magpie while the primary is isolated.
	raw, _ := os.ReadFile(codexLoginsPath(configDir))
	var rows []map[string]any
	_ = json.Unmarshal(raw, &rows)
	var kept []map[string]any
	for _, row := range rows {
		if row["id"] != "bbbbbbbbbbbbbbbb" {
			kept = append(kept, row)
		}
	}
	raw, _ = json.Marshal(kept)
	if err := os.WriteFile(codexLoginsPath(configDir), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	target.Isolated, target.State = false, CodexStatePassed
	if err := store.SaveCodexAccountTarget(target); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.syncAccountIsolation(context.Background()); err != nil {
		t.Fatal(err)
	}
	states, _ := readCodexLoginStates(configDir)
	if !states["aaaaaaaaaaaaaaaa"].On {
		t.Fatalf("primary not restored: %+v", states)
	}
	controls, _ := ctrl.loadControls()
	if len(controls.Accounts) != 0 {
		t.Fatalf("obsolete control kept: %+v", controls.Accounts)
	}
}

func TestCodexProbeResultDoesNotClearMissingTombstone(t *testing.T) {
	logins := []map[string]any{
		{"id": "aaaaaaaaaaaaaaaa", "agent": "codex", "user": "a@example.com", "on": true},
	}
	store, _, _ := codexAccountFixtures(t, logins)
	target := &CodexAccountTarget{
		AccountID: "aaaaaaaaaaaaaaaa", User: "a@example.com", Model: "codex/gpt-5.4",
		Enabled: true, State: CodexStateChecking, Isolated: true,
	}
	if err := store.SaveCodexAccountTarget(target); err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateCodexAccountRoster(target.AccountID, target.User, true); err != nil {
		t.Fatal(err)
	}
	target.State, target.Isolated, target.Reason = CodexStatePassed, false, "stale pass"
	committed, err := store.SaveCodexAccountProbeResult(target, target.Model)
	if err != nil {
		t.Fatal(err)
	}
	if committed {
		t.Fatal("probe result cleared a missing tombstone")
	}
	got, _ := store.CodexAccountTarget(target.AccountID)
	if !got.Missing || !got.Isolated || got.State != CodexStateChecking {
		t.Fatalf("tombstone changed: %+v", got)
	}
}

func TestCodexPreflightResultDoesNotOverwriteManualRecovery(t *testing.T) {
	logins := []map[string]any{
		{"id": "aaaaaaaaaaaaaaaa", "agent": "codex", "user": "a@example.com", "on": true},
	}
	store, _, _ := codexAccountFixtures(t, logins)
	original := &CodexAccountTarget{
		AccountID: "aaaaaaaaaaaaaaaa", User: "a@example.com", Model: "codex/gpt-5.4",
		Enabled: true, State: CodexStateIsolated, Isolated: true,
		CheckedAt: time.Now().Add(-time.Hour).UTC(),
	}
	if err := store.SaveCodexAccountTarget(original); err != nil {
		t.Fatal(err)
	}
	recovered := *original
	recovered.State, recovered.Isolated = CodexStatePassed, false
	recovered.Reason, recovered.CheckedAt = "手动解除隔离", time.Now().UTC()
	if err := store.SaveCodexAccountTarget(&recovered); err != nil {
		t.Fatal(err)
	}
	stale := *original
	stale.Reason, stale.CheckedAt = "预检失败", time.Now().UTC()
	updated, err := store.UpdateCodexAccountPreflightFailure(&stale, original.State, original.CheckedAt)
	if err != nil {
		t.Fatal(err)
	}
	if updated {
		t.Fatal("stale preflight result overwrote manual recovery")
	}
	got, _ := store.CodexAccountTarget(original.AccountID)
	if got.State != CodexStatePassed || got.Isolated || got.Reason != "手动解除隔离" {
		t.Fatalf("manual recovery changed: %+v", got)
	}
}

func TestCodexAccountResultHistory(t *testing.T) {
	logins := []map[string]any{
		{"id": "aaaaaaaaaaaaaaaa", "agent": "codex", "user": "a@example.com", "on": true},
	}
	store, _, _ := codexAccountFixtures(t, logins)
	for i, verdict := range []string{"failed", "passed"} {
		if err := store.AppendCodexResult(&CodexAccountResult{
			ID: string(rune('a' + i)), AccountID: "aaaaaaaaaaaaaaaa", User: "a@example.com",
			Model: "codex/gpt-5.4", PromptID: "candy", Verdict: verdict,
			Detail: verdict, CreatedAt: time.Now().UTC().Add(time.Duration(i) * time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
	}
	rows, _, err := store.CodexAccountResults("aaaaaaaaaaaaaaaa", 1, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Verdict != "passed" {
		t.Fatalf("history = %+v", rows)
	}
}
