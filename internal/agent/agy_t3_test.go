package agent

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/yetone/magpie/internal/access"
	"github.com/yetone/magpie/internal/appdir"
	"github.com/yetone/magpie/internal/catalog"
	"github.com/yetone/magpie/internal/edit"
	"github.com/yetone/magpie/internal/filelock"
	"github.com/yetone/magpie/internal/filememo"
	"github.com/yetone/magpie/internal/gateway"
	"github.com/yetone/magpie/internal/proc"
	"github.com/yetone/magpie/internal/provider"
	"github.com/yetone/magpie/internal/settings"
)

const agyT3Model = "magpie/relay/google/gemini-4-neon"

func agyT3Home(t *testing.T) (*Agent, *Agent) {
	t.Helper()
	home := syncHome(t)
	t.Setenv("T3CODE_HOME", filepath.Join(home, "nightly"))
	t.Setenv("MAGPIE_ADDR", "")
	setPort(t, 3591)
	if err := provider.Save(provider.Provider{ID: "relay", Name: "Relay", Key: "k", Gemini: "http://127.0.0.1:1/v1beta", Models: []string{"google/gemini-4-neon", "google/gemini-4-carbon", "deepseek-v4.1-flash"}}); err != nil {
		t.Fatal(err)
	}
	return agy(home), t3code(home)
}

func agyT3Apply(t *testing.T, a *Agent, values ...string) {
	t.Helper()
	for i := 0; i < len(values); i += 2 {
		if err := a.Apply(values[i], values[i+1]); err != nil {
			t.Fatalf("%s = %q: %v", values[i], values[i+1], err)
		}
	}
}

func checkAgyT3Gateway(t *testing.T, path string) {
	t.Helper()
	inst := gjson.Get(readFile(path), t3AgyInstance)
	cfg := inst.Get("config")
	if inst.Get("driver").Str != "antigravity" || cfg.Get("authMethod").Str != "gemini-api-key" || cfg.Get("apiKey").Str != agentKeyAt(gateway.T3AgyKey, gateway.URL()) {
		t.Fatal("wrong T3 driver, auth method or gateway key")
	}
	urls := inst.Get(`environment.#(name=="GOOGLE_GEMINI_BASE_URL")#`).Array()
	if len(urls) != 1 || urls[0].Get("value").Str != gateway.URL() || urls[0].Get("sensitive").Type != gjson.False {
		t.Fatalf("gateway environment: %v", urls)
	}
}

func TestAgyT3Sync(t *testing.T) {
	a, t3 := agyT3Home(t)
	f := a.Field("t3sync")
	if f == nil || !f.Quiet || f.Label != "T3 Code" || f.Get() != "" || f.Options(nil) != nil {
		t.Fatalf("field before connect: %+v", f)
	}
	if f.Set("on") == nil || f.Set("invalid") == nil {
		t.Fatal("sync accepted without a model")
	}
	if err := f.Set("off"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(t3.Path); !os.IsNotExist(err) {
		t.Fatal("created T3 settings on disconnect")
	}
	distro := agyIn(place{home: t.TempDir(), sys: func(path string) string { return path }})
	if distro.Field("t3sync") != nil {
		t.Fatal("T3 sync offered in WSL")
	}
	const user = `{"driver":"antigravity","config":{"binaryPath":"C:/tools/agy.exe","authMethod":"google"}}`
	const previous = `{"instanceId":"codex","model":"gpt","options":[{"id":"effort","value":"high"}]}`
	writeFile(t, t3.Path, `{"theme":"dark","defaultModelSelection":`+previous+`,"providerInstances":{"antigravity":`+user+`,"other":{"enabled":true},"magpie-antigravity":{"displayName":"Mine","enabled":false,"accentColor":"red","usageAccess":"mine","config":{"extra":123},"environment":[{"name":"X","value":"test","sensitive":true},{"name":"GOOGLE_GEMINI_BASE_URL","value":"old"}]}}}`)
	agyT3Apply(t, a, "model", agyT3Model, "t3sync", "true")
	if len(f.Options(nil)) == 0 || f.Get() != "on" || !provider.AgyT3Sync() || provider.AgyT3Model() != "relay/google/gemini-4-neon" {
		t.Fatal("missing sync state")
	}
	if err := edit.SetJSON(t3.Path, edit.KV{Path: t3AgyInstance + ".config.binaryPath", Value: "my-agy"}); err != nil {
		t.Fatal(err)
	}
	agyT3Apply(t, a, "model", "magpie/relay/google/gemini-4-carbon")
	checkAgyT3Gateway(t, t3.Path)
	raw := readFile(t3.Path)
	inst := gjson.Get(raw, t3AgyInstance)
	for key, want := range map[string]string{"displayName": "Mine", "enabled": "false", "accentColor": "red", "usageAccess": "mine", "config.extra": "123", "config.binaryPath": "my-agy", "environment.0.name": "X", "environment.0.value": "test", "environment.0.sensitive": "true"} {
		if got := inst.Get(key).String(); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	if gjson.Get(raw, t3Default+".model").Str != "gemini-4-carbon" || provider.AgyT3Model() != "relay/google/gemini-4-carbon" {
		t.Fatal("model switch did not sync")
	}
	agyT3Apply(t, a, "t3sync", "false")
	raw = readFile(t3.Path)
	if f.Get() != "" || provider.AgyT3Sync() || provider.AgyT3Model() != "" || edit.HasJSON(t3.Path, t3AgyInstance) || t3Stashed(t3AgyDefault) {
		t.Fatal("sync state remained")
	}
	if !sameJSON(gjson.Get(raw, t3Default).Raw, json.RawMessage(previous)) || gjson.Get(raw, "providerInstances.antigravity").Raw != user || !gjson.Get(raw, "providerInstances.other.enabled").Bool() || gjson.Get(raw, "theme").Str != "dark" {
		t.Fatalf("user settings changed: %s", raw)
	}
}

func TestAgyT3ModelAndEffort(t *testing.T) {
	a, t3 := agyT3Home(t)
	writeFile(t, t3.Path, `{"providerInstances":{"antigravity":{"config":{"binaryPath":"agy-local"}}}}`)
	agyT3Apply(t, a, "model", agyT3Model, "t3sync", "1")
	inst := gjson.Get(readFile(t3.Path), t3AgyInstance)
	if inst.Get("displayName").Str != "magpie · Antigravity" || !inst.Get("enabled").Bool() || inst.Get("config.binaryPath").Str != "agy-local" {
		t.Fatal("instance defaults or binary path missing")
	}
	check := func(model, level string) {
		t.Helper()
		selection := gjson.Get(readFile(t3.Path), t3Default)
		if selection.Get("model").Str != model || selection.Get("instanceId").Str != t3AgyID {
			t.Fatalf("selection %s, want %s", selection, model)
		}
		options := selection.Get("options")
		if level == "" && options.Exists() || level != "" && (len(options.Array()) != 1 || options.Get("0.id").Str != "thought_level" || options.Get("0.value").Str != level) {
			t.Errorf("options %s, want level %q", options, level)
		}
	}
	check("gemini-4-neon", "")
	for _, level := range []string{"low", "medium", "high", "xhigh", ""} {
		agyT3Apply(t, a, "effort", level)
		check("gemini-4-neon", level)
	}
	agyT3Apply(t, a, "effort", "max")
	check("gemini-4-neon", "")
	agyT3Apply(t, a, "model", agyT3Model+":high")
	check("gemini-4-neon", "high")
	agyT3Apply(t, a, "model", "magpie/relay/deepseek-v4.1-flash")
	check("antigravity-default", "")
	if got := provider.AgyT3Model(); got != "relay/deepseek-v4.1-flash" {
		t.Fatalf("route %q", got)
	}
	agyT3Apply(t, a, "t3sync", "0")
	if edit.HasJSON(t3.Path, t3Default) {
		t.Fatal("prior absence not restored")
	}
}

func TestAgyT3ConcurrentDetailsDisconnect(t *testing.T) {
	agyT3Home(t)
	if err := provider.SetAgyT3(true, agyT3Model); err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	done := make(chan error)
	go func() {
		<-start
		done <- provider.SetAgySubagentModel("relay/deepseek-v4.1-flash")
	}()
	go func() {
		<-start
		done <- provider.SetAgentEffort("agy", "high")
	}()
	close(start)
	if err := errors.Join(provider.SetAgyT3(false, ""), <-done, <-done); err != nil {
		t.Fatal(err)
	}
	s := settings.Load()
	if s.AgyT3Sync || s.AgyT3Model != "" || s.AgySubagentModel != "relay/deepseek-v4.1-flash" || s.AgentEfforts["agy"] != "high" {
		t.Fatalf("concurrent edits left sync=%v route=%q subagent=%q effort=%q", s.AgyT3Sync, s.AgyT3Model, s.AgySubagentModel, s.AgentEfforts["agy"])
	}
}

func TestAgyT3HeldLaunchModel(t *testing.T) {
	a, t3 := agyT3Home(t)
	agyT3Apply(t, a, "model", agyT3Model, "t3sync", "on")
	path := agySettingsFile()
	// Only a settled file stays cached throughout a hold.
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	defer filememo.Hold()()
	if got := a.Field("model").Get(); got != agyT3Model {
		t.Fatalf("initial model %q", got)
	}
	const next = "relay/google/gemini-4-carbon"
	raw, err := edit.PatchJSON([]byte(readFile(path)), []edit.KV{{Path: "model", Value: "magpie/" + next}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, path, string(raw))
	if err := a.Field("effort").Set("high"); err != nil {
		t.Fatal(err)
	}
	selection := gjson.Get(readFile(t3.Path), t3Default)
	if selection.Get("model").Str != "gemini-4-carbon" || selection.Get("options.0.value").Str != "high" || provider.AgyT3Model() != next {
		t.Fatalf("selection %s, route %q", selection, provider.AgyT3Model())
	}
}

func TestAgyT3HeldEffort(t *testing.T) {
	a, t3 := agyT3Home(t)
	agyT3Apply(t, a, "model", agyT3Model, "t3sync", "on", "effort", "low")
	defer filememo.Hold()()
	defer provider.Hold()()
	if got := provider.AgentEffort("agy"); got != "low" {
		t.Fatalf("initial effort %q", got)
	}
	raw, err := edit.PatchJSON([]byte(readFile(settings.Path())), []edit.KV{{Path: "agentEfforts.agy", Value: "medium"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, settings.Path(), string(raw))
	if err := a.Field("t3sync").Set("on"); err != nil {
		t.Fatal(err)
	}
	if got := gjson.Get(readFile(t3.Path), t3Default+".options.0.value").Str; got != "medium" {
		t.Fatalf("synced held effort %q", got)
	}
}

func TestAgyT3HeldGatewayPort(t *testing.T) {
	a, t3 := agyT3Home(t)
	agyT3Apply(t, a, "model", agyT3Model, "t3sync", "on")
	path := settings.Path()
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	defer filememo.Hold()()
	before := gateway.URL()
	// Another process moves the port without invalidating this request's cache.
	raw, err := edit.PatchJSON([]byte(readFile(path)), []edit.KV{{Path: "port", Value: 3594}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, path, string(raw))
	if gateway.URL() != before {
		t.Fatal("expected the old port before taking the T3 lock")
	}
	if err := t3.Sync(); err != nil {
		t.Fatal(err)
	}
	if gateway.URL() != "http://127.0.0.1:3594" {
		t.Fatal("T3 lock did not refresh settings")
	}
	checkAgyT3Gateway(t, t3.Path)
}

func TestAgyT3PortAndManualDefault(t *testing.T) {
	a, t3 := agyT3Home(t)
	agyT3Apply(t, a, "model", agyT3Model, "t3sync", "on")
	if t3.Wired() || t3.Check() != "" || t3.Field("provider").Get() != "" || a.Check() != "" {
		t.Fatal("agy instance confused with Claude or Codex")
	}
	if err := edit.SetJSON(t3.Path, edit.KV{Path: t3Default, Value: map[string]string{"instanceId": "manual", "model": "mine"}}); err != nil {
		t.Fatal(err)
	}
	setPort(t, 3594)
	if d := a.Drift(); d == nil || d.Kind != "unwired" {
		t.Fatalf("port drift: %+v", d)
	}
	if err := a.Reapply(); err != nil {
		t.Fatal(err)
	}
	checkAgyT3Gateway(t, t3.Path)
	for i, sync := range []func() error{a.Sync, t3.Sync} {
		setPort(t, 3592+i)
		if a.Check() == "" {
			t.Fatal("old port not detected")
		}
		if err := edit.SetJSON(t3.Path, edit.KV{Path: t3AgyInstance + ".config.apiKey", Value: "old"}); err != nil {
			t.Fatal(err)
		}
		if err := sync(); err != nil {
			t.Fatal(err)
		}
		checkAgyT3Gateway(t, t3.Path)
		if t3.Wired() || a.Check() != "" {
			t.Fatal("wrong wiring after sync")
		}
	}
	agyT3Apply(t, t3, "provider", magpieID)
	if err := t3.Disconnect(); err != nil {
		t.Fatal(err)
	}
	checkAgyT3Gateway(t, t3.Path)
	agyT3Apply(t, a, "t3sync", "")
	if got, _ := edit.GetJSON(t3.Path, t3Default+".instanceId"); got != "manual" || t3Stashed(t3AgyDefault) {
		t.Fatal("manual default lost or stash retained")
	}
}

func TestAgyT3Disconnect(t *testing.T) {
	for _, how := range []string{"Disconnect", "Leave", "startup file removed", "own model", "model reset"} {
		t.Run(how, func(t *testing.T) {
			a, t3 := agyT3Home(t)
			writeFile(t, t3.Path, `{"defaultModelSelection":{"instanceId":"original"}}`)
			agyT3Apply(t, a, "model", agyT3Model, "t3sync", "on")
			if err := edit.SetJSON(t3.Path, edit.KV{Path: t3Default + ".instanceId", Value: "temporary"}); err != nil {
				t.Fatal(err)
			}
			agyT3Apply(t, a, "model", "magpie/relay/google/gemini-4-carbon")
			var err error
			switch how {
			case "Disconnect":
				err = a.Disconnect()
			case "Leave":
				err = a.Leave()
			case "startup file removed":
				if err := os.Remove(agySettingsFile()); err != nil {
					t.Fatal(err)
				}
				err = a.Disconnect()
			case "own model":
				err = a.Apply("model", "gemini-4-argon")
			case "model reset":
				err = a.Apply("model", "")
			}
			if err != nil {
				t.Fatal(err)
			}
			if got, _ := edit.GetJSON(t3.Path, t3Default+".instanceId"); got != "temporary" || provider.AgyT3Sync() || provider.AgyT3Model() != "" || edit.HasJSON(t3.Path, t3AgyInstance) || t3Stashed(t3AgyDefault) {
				t.Fatalf("cleanup left %s", readFile(t3.Path))
			}
		})
	}
}

func TestAgyT3CorruptSettings(t *testing.T) {
	a, t3 := agyT3Home(t)
	agyT3Apply(t, a, "model", agyT3Model)
	for _, raw := range []string{"", "{", "null", "[]", `{"providerInstances":[]}`, `{"providerInstances":{"magpie-antigravity":{"environment":{}}}}`} {
		writeFile(t, t3.Path, raw)
		if a.Apply("t3sync", "on") == nil || t3.Sync() == nil || readFile(t3.Path) != raw || provider.AgyT3Sync() || t3Stashed(t3AgyDefault) {
			t.Fatalf("accepted invalid settings %q", raw)
		}
	}
	writeFile(t, t3.Path, "{}")
	agyT3Apply(t, a, "t3sync", "on")
	writeFile(t, t3.Path, "{")
	if a.Apply("t3sync", "off") == nil || a.Apply("effort", "high") == nil || a.Apply("model", "magpie/relay/deepseek-v4.1-flash") == nil || a.Sync() == nil {
		t.Fatal("sync accepted corrupt settings")
	}
	if readFile(t3.Path) != "{" || !provider.AgyT3Sync() || provider.AgentEffort("agy") != "" || a.Field("model").Get() != agyT3Model || !t3Stashed(t3AgyDefault) {
		t.Fatal("failed sync lost prior state")
	}
	if err := os.Remove(t3.Path); err != nil {
		t.Fatal(err)
	}
	if a.Field("t3sync").Get() != "on" || a.Check() == "" {
		t.Fatal("missing file hid the switch or drift")
	}
	agyT3Apply(t, a, "t3sync", "off")
	fileGone(t, t3.Path)
	if provider.AgyT3Sync() || provider.AgyT3Model() != "" {
		t.Fatal("route remained after turning sync off")
	}
}

func TestAgyT3MissingInstance(t *testing.T) {
	a, t3 := agyT3Home(t)
	agyT3Apply(t, a, "model", agyT3Model, "t3sync", "on")
	if err := edit.DelJSON(t3.Path, t3AgyInstance); err != nil {
		t.Fatal(err)
	}
	if a.Field("t3sync").Get() != "on" || !strings.Contains(a.Check(), "T3 Code") {
		t.Fatal("missing instance hid the switch or drift")
	}
	agyT3Apply(t, a, "t3sync", "")
	if provider.AgyT3Sync() || provider.AgyT3Model() != "" || a.Field("t3sync").Get() != "" || a.Check() != "" || edit.HasJSON(t3.Path, t3Default) {
		t.Fatal("missing instance prevented disconnect")
	}
}

func TestAgyT3StoredModel(t *testing.T) {
	syncHome(t)
	t.Setenv("T3CODE_HOME", filepath.Join(t.TempDir(), "nightly"))
	for _, suffix := range []string{":none", ":minimal"} {
		want := "relay/model" + suffix
		if err := provider.SetAgyT3(true, want); err != nil || provider.AgyT3Model() != want {
			t.Fatalf("model suffix %q: %q, %v", suffix, provider.AgyT3Model(), err)
		}
	}
	if err := settings.Save(settings.Settings{AgyT3Model: "bare"}); err == nil {
		t.Fatal("settings accepted a bare model")
	}
	if err := provider.SetAgyT3(true, " magpie/relay/org/name:free:xhigh "); err != nil {
		t.Fatal(err)
	}
	if err := provider.SetAgyT3(true, "magpie/bare"); err == nil {
		t.Fatal("invalid route saved")
	}
	if got := settings.Load(); !got.AgyT3Sync || got.AgyT3Model != "relay/org/name:free" {
		t.Fatalf("stored %q", got.AgyT3Model)
	}
	if err := provider.SetAgyT3(false, "unused"); err != nil {
		t.Fatal(err)
	}
	if got := settings.Load(); got.AgyT3Sync || got.AgyT3Model != "" {
		t.Fatal("route not cleared")
	}
}

func TestAgyT3UnreadableSettings(t *testing.T) {
	a, t3 := agyT3Home(t)
	agyT3Apply(t, a, "model", agyT3Model)
	if err := os.MkdirAll(t3.Path, 0o755); err != nil {
		t.Fatal(err)
	}
	if a.Apply("t3sync", "on") == nil || a.Apply("t3sync", "off") == nil || t3.Sync() == nil {
		t.Fatal("unreadable T3 settings treated as absent")
	}
	if !isDir(t3.Path) || provider.AgyT3Sync() || t3Stashed(t3AgyDefault) {
		t.Fatal("failed read changed the file or settings")
	}
}

func TestAgyT3Preview(t *testing.T) {
	a, t3 := agyT3Home(t)
	writeFile(t, t3.Path, `{"defaultModelSelection":{"instanceId":"original"}}`)
	agyT3Apply(t, a, "model", agyT3Model, "t3sync", "on")
	before := readFile(t3.Path)
	changes := previewOf(t, a)
	if readFile(t3.Path) != before || !provider.AgyT3Sync() || !a.Wired() {
		t.Fatal("preview changed the source settings")
	}
	for _, c := range changes {
		if c.Path != t3.Path {
			continue
		}
		diff := []FileChange{c}
		removed := previewSays(diff, "-", t3AgyID) || previewSays(diff, "~", t3AgyID)
		restored := previewSays(diff, "+", "original") || previewSays(diff, "~", "original")
		if removed && restored {
			return
		}
	}
	t.Fatalf("missing T3 removal or default restoration: %+v", changes)
}

func TestAgyT3PreviewOutsideHome(t *testing.T) {
	a, _ := agyT3Home(t)
	agyT3Apply(t, a, "model", agyT3Model, "t3sync", "on")
	t.Setenv("T3CODE_HOME", t.TempDir())
	a = agy(os.Getenv("HOME"))
	if _, err := DisconnectPreview(a, "unused"); err == nil || err.Error() != "the agent's files are outside home" {
		t.Fatalf("outside-home preview: %v", err)
	}
}

func TestPreviewEnvWindowsCase(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows environment keys are case insensitive")
	}
	home, tmp := syncHome(t), t.TempDir()
	t.Setenv("T3Code_Home", filepath.Join(home, "nightly"))
	t.Setenv("UserProfile", home)
	want := map[string]string{"T3CODE_HOME": filepath.Join(tmp, "nightly"), "USERPROFILE": tmp, "HOME": tmp}
	for _, entry := range previewEnv(home, tmp) {
		k, v, _ := strings.Cut(entry, "=")
		k = strings.ToUpper(k)
		if path, ok := want[k]; ok {
			if v != path {
				t.Fatalf("%s = %q, want %q", k, v, path)
			}
			delete(want, k)
		}
	}
	if len(want) != 0 {
		t.Fatalf("missing variables: %v", want)
	}
}

func TestAgyT3DisconnectRetry(t *testing.T) {
	a, t3 := agyT3Home(t)
	writeFile(t, t3.Path, `{"defaultModelSelection":{"instanceId":"original"}}`)
	agyT3Apply(t, a, "model", agyT3Model, "t3sync", "on")
	repaired := readFile(t3.Path)
	writeFile(t, t3.Path, "{")
	if a.Disconnect() == nil || !a.Disconnected() || !provider.AgyT3Sync() || a.Field("model").Get() != agyT3Model {
		t.Fatal("failed disconnect lost the pending cleanup")
	}
	writeFile(t, t3.Path, repaired)
	if err := a.Disconnect(); err != nil {
		t.Fatal(err)
	}
	fileGone(t, agySettingsFile())
	if got, _ := edit.GetJSON(t3.Path, t3Default+".instanceId"); got != "original" || edit.HasJSON(t3.Path, t3AgyInstance) || provider.AgyT3Sync() || a.Wired() || a.Field("model").Get() != "" {
		t.Fatalf("retry left agy connected: %s", readFile(t3.Path))
	}
}

func TestAgyT3ManualDefault(t *testing.T) {
	for _, action := range []string{"sync", "effort", "model"} {
		t.Run(action, func(t *testing.T) {
			a, t3 := agyT3Home(t)
			writeFile(t, t3.Path, `{"defaultModelSelection":{"instanceId":"original"}}`)
			agyT3Apply(t, a, "model", agyT3Model, "t3sync", "on")
			manual := json.RawMessage(`{"instanceId":"manual","model":"latest"}`)
			if err := edit.SetJSON(t3.Path, edit.KV{Path: t3Default, Value: manual}); err != nil {
				t.Fatal(err)
			}
			switch action {
			case "sync":
				if err := a.Sync(); err != nil {
					t.Fatal(err)
				}
			case "effort":
				agyT3Apply(t, a, "effort", "medium")
			case "model":
				agyT3Apply(t, a, "model", agyT3Model+":high")
			}
			if id, _ := edit.GetJSON(t3.Path, t3Default+".instanceId"); (id == t3AgyID) != (action != "sync") {
				t.Fatalf("default after %s: %q", action, id)
			}
			agyT3Apply(t, a, "t3sync", "off")
			if !sameJSON(gjson.Get(readFile(t3.Path), t3Default).Raw, manual) {
				t.Fatalf("lost latest manual choice: %s", readFile(t3.Path))
			}
		})
	}
}

func TestAgyT3TakeDefaultRollback(t *testing.T) {
	a, t3 := agyT3Home(t)
	writeFile(t, t3.Path, `{"defaultModelSelection":{"instanceId":"original"}}`)
	agyT3Apply(t, a, "model", agyT3Model, "t3sync", "on")
	prev := unstashPeek(t3AgyDefault)
	// A directory in place of the destination makes the final write fail.
	link := agyT3Link{path: t.TempDir()}
	manual := gjson.Parse(`{"instanceId":"manual"}`)
	if err := link.takeDefault(manual, []byte("{}"), provider.AgyT3Model()); err == nil || unstashPeek(t3AgyDefault) != prev {
		t.Fatalf("failed takeover lost the previous default: %v", err)
	}
}

func TestAgyT3ClearRollback(t *testing.T) {
	a, t3 := agyT3Home(t)
	agyT3Apply(t, a, "model", agyT3Model, "t3sync", "on")
	before, route := readFile(t3.Path), provider.AgyT3Model()
	failure := errors.New("stash write failed")
	err := clearAgyT3(t3.Path, func(map[string]string) error {
		if provider.AgyT3Sync() || edit.HasJSON(t3.Path, t3AgyInstance) {
			t.Fatal("stash failure did not exercise both writes")
		}
		return failure
	})
	if !errors.Is(err, failure) || !provider.AgyT3Sync() || provider.AgyT3Model() != route || readFile(t3.Path) != before || !t3Stashed(t3AgyDefault) {
		t.Fatalf("incomplete rollback: %v", err)
	}
	agyT3Apply(t, a, "t3sync", "off")
	if provider.AgyT3Sync() || edit.HasJSON(t3.Path, t3AgyInstance) || t3Stashed(t3AgyDefault) {
		t.Fatal("retry did not clear T3")
	}
}

func TestAgyT3OwnModelRollback(t *testing.T) {
	a, t3 := agyT3Home(t)
	agyT3Apply(t, a, "model", agyT3Model, "t3sync", "on")
	before, launch := readFile(t3.Path), readFile(agySettingsFile())
	if err := os.Mkdir(a.Path, 0o700); err != nil {
		t.Fatal(err)
	}
	if a.Apply("model", "gemini-4-argon") == nil || !provider.AgyT3Sync() || readFile(t3.Path) != before || readFile(agySettingsFile()) != launch {
		t.Fatal("failed model switch disconnected agy or T3")
	}
	if err := os.Remove(a.Path); err != nil {
		t.Fatal(err)
	}
	agyT3Apply(t, a, "model", "gemini-4-argon")
	fileGone(t, agySettingsFile())
	if provider.AgyT3Sync() || edit.HasJSON(t3.Path, t3AgyInstance) || a.Field("model").Get() != "gemini-4-argon" {
		t.Fatal("retry did not switch to the own model")
	}
}

func TestAgyT3Plugin(t *testing.T) {
	home, path, _, _ := agyPluginHome(t, `{"model":"mine"}`)
	moveAgy(t, home)
	t.Setenv("T3CODE_HOME", filepath.Join(home, "nightly"))
	t.Setenv("MAGPIE_ADDR", "")
	setPort(t, 3591)
	a, err := Find("agy")
	if err != nil || a.Plugin == "" || a.Field("t3sync") == nil {
		t.Fatalf("plugin missing T3 sync: %v", err)
	}
	t3 := agyT3Path(home)
	agyT3Apply(t, a, "model", "magpie/deepseek/pro", "t3sync", "on", "model", "magpie/deepseek/flash", "effort", "high")
	if provider.AgyT3Model() != "deepseek/flash" || gjson.Get(readFile(t3), t3Default+".options.0.value").Str != "high" {
		t.Fatalf("plugin lost model or effort: %s", readFile(t3))
	}
	setPort(t, 3594)
	if a.Check() == "" {
		t.Fatal("plugin missed port change")
	}
	if err := a.Sync(); err != nil || a.Check() != "" {
		t.Fatalf("port sync: %v, %s", err, a.Check())
	}
	checkAgyT3Gateway(t, t3)
	before := readFile(t3)
	writeFile(t, t3, "{")
	for _, model := range []string{"magpie/deepseek/pro", "other", ""} {
		if a.Apply("model", model) == nil || a.Field("model").Get() != "magpie/deepseek/flash" || !provider.AgyT3Sync() || a.Check() == "" {
			t.Fatalf("failed plugin switch to %q lost wiring", model)
		}
	}
	if a.Disconnect() == nil || !provider.AgyT3Sync() || a.Field("model").Get() != "magpie/deepseek/flash" {
		t.Fatal("failed plugin disconnect lost wiring")
	}
	writeFile(t, t3, before)
	if err := a.Disconnect(); err != nil {
		t.Fatal(err)
	}
	fileGone(t, overOf(path))
	if provider.AgyT3Sync() || edit.HasJSON(t3, t3AgyInstance) || a.Wired() || a.Field("model").Get() != "mine" {
		t.Fatal("plugin disconnect left wiring behind")
	}
}

func TestAgyT3GatewayIdentity(t *testing.T) {
	a, t3 := agyT3Home(t)
	agyT3Apply(t, a, "model", agyT3Model, "t3sync", "on")
	checkAgyT3Gateway(t, t3.Path)
	if got, _ := edit.GetJSON(t3.Path, t3AgyInstance+".config.apiKey"); got != gateway.TokenFor(gateway.T3AgyKey) {
		t.Fatal("missing loopback key suffix")
	}
	if err := settings.SetLocalKey(true); err != nil {
		t.Fatal(err)
	}
	if err := a.Sync(); err != nil {
		t.Fatal(err)
	}
	checkAgyT3Gateway(t, t3.Path)
	if got, _ := edit.GetJSON(t3.Path, t3AgyInstance+".config.apiKey"); got != gateway.LocalKey()+"-"+gateway.T3AgyKey {
		t.Fatal("missing local key suffix")
	}
	if err := access.ConfigureLAN(true, false); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MAGPIE_ADDR", "192.0.2.10:3591")
	if err := a.Sync(); err != nil {
		t.Fatal(err)
	}
	inst := gjson.Get(readFile(t3.Path), t3AgyInstance)
	if inst.Get("config.apiKey").Str != access.LANSecret() || inst.Get("environment.0.value").Str != "http://192.0.2.10:3591/agent/t3code-agy" || a.Check() != "" {
		t.Fatal("shared endpoint lost T3 identity")
	}
}

func TestAgyT3PluginFirstSync(t *testing.T) {
	for _, mode := range []string{"off", "on"} {
		t.Run(mode, func(t *testing.T) {
			home, path, _, _ := agyPluginHome(t, `{"model":"magpie/deepseek/pro","modelProvider":"gemini"}`)
			t.Setenv("T3CODE_HOME", filepath.Join(home, "nightly"))
			setPort(t, 3591)
			if err := provider.SetAgyT3(mode == "on", "deepseek/flash"); err != nil {
				t.Fatal(err)
			}
			moveAgy(t, home)
			a, err := Find("agy")
			if err != nil || a.Plugin == "" || unstashPeek("plugin:agy:"+overOf(path)) != "" {
				t.Fatalf("expected an unmigrated plugin: %v", err)
			}
			if err := a.Sync(); err != nil {
				t.Fatal(err)
			}
			if edit.HasJSON(path, "model") || a.Start().Model != "magpie/deepseek/pro" || unstashPeek("plugin:agy:"+overOf(path)) == "" {
				t.Fatal("first sync did not migrate the legacy model")
			}
			if mode == "off" {
				fileGone(t, agyT3Path(home))
				return
			}
			checkAgyT3Gateway(t, agyT3Path(home))
			if provider.AgyT3Model() != "deepseek/pro" {
				t.Fatal("T3 did not follow the migrated model")
			}
		})
	}
}

func TestAgyT3PluginFirstSyncRollback(t *testing.T) {
	const legacy = `{"model":"magpie/deepseek/pro","modelProvider":"gemini"}`
	home, path, _, _ := agyPluginHome(t, legacy)
	t.Setenv("T3CODE_HOME", filepath.Join(home, "nightly"))
	setPort(t, 3591)
	model, providerKey := "agy:"+path+":model", "agy:"+path+":modelProvider"
	stash(map[string]string{model: "mine", providerKey: "vertex"})
	if err := provider.SetAgyT3(true, "deepseek/flash"); err != nil {
		t.Fatal(err)
	}
	moveAgy(t, home)
	a, err := Find("agy")
	if err != nil || a.Plugin == "" {
		t.Fatalf("missing plugin: %v", err)
	}
	t3 := agyT3Path(home)
	writeFile(t, t3, "{")
	if err := a.Sync(); err == nil {
		t.Fatal("sync accepted corrupt T3 settings")
	}
	if readFile(path) != legacy || unstashPeek(model) != "mine" || unstashPeek(providerKey) != "vertex" || unstashPeek("plugin:agy:"+overOf(path)) != "" {
		t.Fatal("failed handover changed legacy settings or stash")
	}
	fileGone(t, overOf(path))
	writeFile(t, t3, "{}")
	if err := a.Sync(); err != nil {
		t.Fatal(err)
	}
	checkAgyT3Gateway(t, t3)
	if a.Start().Model != "magpie/deepseek/pro" || provider.AgyT3Model() != "deepseek/pro" {
		t.Fatal("retry did not migrate the original route")
	}
	if err := a.Disconnect(); err != nil {
		t.Fatal(err)
	}
	fileGone(t, overOf(path))
	if got := gjson.Parse(readFile(path)); got.Get("model").Str != "mine" || got.Get("modelProvider").Str != "vertex" {
		t.Fatalf("disconnect lost original settings: %v", got)
	}
	if provider.AgyT3Sync() || provider.AgyT3Model() != "" || edit.HasJSON(t3, t3AgyInstance) || unstashPeek("plugin:agy:"+overOf(path)) != "" {
		t.Fatal("disconnect left the migrated route or plugin stash")
	}
}

func TestAgyT3PreviewCompositeSecrets(t *testing.T) {
	a, t3 := agyT3Home(t)
	writeFile(t, t3.Path, `{"providerInstances":{"magpie-antigravity":{"config":{"launchArgs":["--api-key","arr-secret-1","--settings","{\"env\":{\"API_KEY\":\"inline-secret-2\"}}","--flag=flag-secret-4"],"credentials":{"value":"obj-secret-3","nested":[{"data":"nested-secret-5"}]},"privateKey":["key-secret-6"],"binaryPath":"keep-visible"}}}}`)
	agyT3Apply(t, a, "model", agyT3Model, "t3sync", "on")
	changes := previewOf(t, a)
	out, err := json.Marshal(changes)
	if err != nil || bytes.Contains(out, []byte("-secret-")) || !previewSays(changes, "-", "keep-visible") {
		t.Fatalf("missing T3 diff or exposed composite credential: %v", err)
	}
}

func TestAgyT3PreviewSecrets(t *testing.T) {
	for _, layout := range []string{"compact", "indented"} {
		t.Run(layout, func(t *testing.T) {
			a, t3 := agyT3Home(t)
			if err := settings.SetLocalKey(true); err != nil {
				t.Fatal(err)
			}
			writeFile(t, t3.Path, `{"defaultModelSelection":{"instanceId":"original","options":[{"refreshToken":"restored-private"}]},"providerInstances":{"other":{"config":{"apiKey":"other-private"}},"magpie-antigravity":{"environment":[{"name":"VAR","value":"flagged-private","sensitive":true},{"name":"SERVICE_TOKEN","value":"named-private","sensitive":false}],"config":{"headers":{"Cookie":"cookie-private","AUTHORIZATION":"auth-private"}}}}}`)
			agyT3Apply(t, a, "model", agyT3Model, "t3sync", "on")
			credentials := json.RawMessage(`{"value":123456,"nested":[987654]}`)
			if err := edit.SetJSON(t3.Path, edit.KV{Path: t3AgyInstance + ".config.credentials", Value: credentials}); err != nil {
				t.Fatal(err)
			}
			key := gateway.LocalKey()
			var buf bytes.Buffer
			raw := []byte(readFile(t3.Path))
			if key == "" || !bytes.Contains(raw, []byte(key)) {
				t.Fatal("missing local key in fixture")
			}
			var err error
			if layout == "compact" {
				err = json.Compact(&buf, raw)
			} else {
				err = json.Indent(&buf, raw, "", "  ")
			}
			if err != nil {
				t.Fatal(err)
			}
			writeFile(t, t3.Path, buf.String())
			changes := previewOf(t, a)
			out, err := json.Marshal(changes)
			if err != nil || bytes.Contains(out, []byte(key)) || bytes.Contains(out, []byte("-private")) {
				t.Fatalf("preview exposed a credential or failed to marshal: %v", err)
			}
			if bytes.Contains(out, []byte("123456")) || bytes.Contains(out, []byte("987654")) {
				t.Fatal("preview exposed a numeric credential")
			}
			if !previewSays(changes, "-", t3AgyID) || !previewSays(changes, "~", "original") || !previewSays(changes, "-", `"value": "••••"`) {
				t.Fatal("missing removal, restoration or masked environment value")
			}
			if readFile(t3.Path) != buf.String() {
				t.Fatal("preview modified the original")
			}
		})
	}
	if strings.Contains(string(sanitizeT3Preview([]byte(`{"api_key":"broken-private"`))), "broken-private") {
		t.Fatal("invalid JSON leaked")
	}
}

func TestAgyT3PreviewGatewayArgs(t *testing.T) {
	_, t3 := agyT3Home(t)
	if err := settings.SetLocalKey(true); err != nil {
		t.Fatal(err)
	}
	agyT3Apply(t, t3, "provider", magpieID)
	key := gateway.LocalKey()
	if args, _ := edit.GetJSON(t3.Path, t3Instance+".config.launchArgs"); key == "" || !strings.Contains(args, key) {
		t.Fatal("fixture missing the inline gateway key")
	}
	changes := previewOf(t, t3)
	out, err := json.Marshal(changes)
	if err != nil || bytes.Contains(out, []byte(key)) || !previewSays(changes, "-", "launchArgs") {
		t.Fatalf("missing or unmasked launch arguments: %v", err)
	}
}

func TestAgyT3PreviewLinkedOutside(t *testing.T) {
	a, t3 := agyT3Home(t)
	if err := os.MkdirAll(t3.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	moveBehindLink(t, t3.Dir)
	for _, exists := range []bool{false, true} {
		if exists {
			writeFile(t, t3.Path, "{}")
		}
		if _, err := DisconnectPreview(a, "unused"); err == nil || err.Error() != "the agent's files are outside home" {
			t.Fatalf("outside link, existing file %v: %v", exists, err)
		}
	}
}

func TestAgyT3OffKeepsUserInstance(t *testing.T) {
	a, t3 := agyT3Home(t)
	const original = `{"providerInstances":{"magpie-antigravity":{"displayName":"personal","config":{"apiKey":"mine"}}}}`
	writeFile(t, t3.Path, original)
	if provider.AgyT3Sync() {
		t.Fatal("sync unexpectedly enabled")
	}
	for _, sync := range []func() error{t3.Sync, func() error { return syncAgyT3Gateway(t3.Path, gateway.URL) }, func() error { return a.Field("t3sync").Set("off") }} {
		if err := sync(); err != nil || readFile(t3.Path) != original {
			t.Fatalf("user instance changed with sync off: %v", err)
		}
	}
}

func TestAgyT3RewireKeepsLevel(t *testing.T) {
	a, t3 := agyT3Home(t)
	if err := catalog.SaveLive("relay", "http://127.0.0.1:1/v1beta", []catalog.Model{{ID: "google/gemini-4-neon", Efforts: []string{"low", "high"}}}); err != nil {
		t.Fatal(err)
	}
	writeFile(t, t3.Path, `{"defaultModelSelection":{"instanceId":"original"}}`)
	agyT3Apply(t, a, "model", agyT3Model+":high", "t3sync", "on")
	if why := a.Check(); why != "" {
		t.Fatal(why)
	}
	if err := edit.SetJSON(t3.Path, edit.KV{Path: t3Default, Value: json.RawMessage(`{"instanceId":"manual","model":"mine"}`)}); err != nil {
		t.Fatal(err)
	}
	assertManual := func() {
		t.Helper()
		if a.Start().Model != agyT3Model+":high" || gjson.Get(readFile(t3.Path), t3Default+".instanceId").Str != "manual" {
			t.Fatal("gateway maintenance changed agy's level or T3's manual default")
		}
	}
	on := []*Agent{a}
	setPort(t, 3592)
	if moved, err := Rewire(on); err != nil || len(moved) != 1 {
		t.Fatalf("rewire: %v, %v", moved, err)
	}
	assertManual()
	checkAgyT3Gateway(t, t3.Path)
	if err := settings.SetLocalKey(true); err != nil {
		t.Fatal(err)
	}
	if _, err := RekeyHere(on); err != nil {
		t.Fatal(err)
	}
	assertManual()
	checkAgyT3Gateway(t, t3.Path)
	setPort(t, 3593)
	if err := a.Reapply(); err != nil {
		t.Fatal(err)
	}
	assertManual()
	checkAgyT3Gateway(t, t3.Path)
	agyT3Apply(t, a, "t3sync", "off")
	assertManual()
}

func TestAgyT3RekeyLAN(t *testing.T) {
	for _, adapter := range []string{"builtin", "plugin"} {
		t.Run(adapter, func(t *testing.T) {
			var a *Agent
			model := agyT3Model
			if adapter == "plugin" {
				home, _, _, _ := agyPluginHome(t, "{}")
				t.Setenv("T3CODE_HOME", filepath.Join(home, "nightly"))
				moveAgy(t, home)
				var err error
				a, err = Find("agy")
				if err != nil || a.Plugin == "" {
					t.Fatalf("plugin unavailable: %v", err)
				}
				model = "magpie/deepseek/pro:high"
			} else {
				a, _ = agyT3Home(t)
			}
			t.Setenv("MAGPIE_ADDR", "192.0.2.10:3591")
			if err := access.ConfigureLAN(true, true); err != nil {
				t.Fatal(err)
			}
			agyT3Apply(t, a, "model", model, "t3sync", "on")
			checkLaunch := func() {
				t.Helper()
				launch := a.Start().Model
				if launch != model {
					t.Fatalf("launch model %q, want %q", launch, model)
				}
				if adapter != "plugin" {
					return
				}
				entry := agyCustom(a.Path)[launch]
				if gjson.GetBytes(entry, "modelName").Str != "deepseek/pro" || gjson.GetBytes(entry, "thinkingLevel").Str != "high" {
					t.Fatalf("plugin launch model %q has no matching custom model: %s", launch, entry)
				}
			}
			checkLaunch()
			path := agyT3Path(os.Getenv("HOME"))
			old := access.LANSecret()
			if old == "" || gjson.Get(readFile(path), t3AgyInstance+".config.apiKey").Str != old || a.Check() != "" {
				t.Fatal("initial LAN wiring failed")
			}
			if err := access.ConfigureLAN(true, true); err != nil {
				t.Fatal(err)
			}
			key := access.LANSecret()
			if why := a.Check(); key == old || !strings.Contains(why, "apiKey") || strings.Contains(why, old) || strings.Contains(why, key) {
				t.Fatal("key rotation not reported safely")
			}
			if moved, err := Rekey(OnGateway()); err != nil || !slices.Contains(moved, a.Name) {
				t.Fatalf("rekey: %v, %v", moved, err)
			}
			if gjson.Get(readFile(path), t3AgyInstance+".config.apiKey").Str != key || a.Check() != "" {
				t.Fatal("T3 still has the stale LAN key")
			}
			checkLaunch()
		})
	}
}

func TestAgyT3StashAcrossReset(t *testing.T) {
	a, t3 := agyT3Home(t)
	writeFile(t, t3.Path, `{"defaultModelSelection":{"instanceId":"original"}}`)
	agyT3Apply(t, a, "model", agyT3Model, "t3sync", "on")
	before := stashLoad()
	if err := edit.SetJSON(t3.Path, edit.KV{Path: t3Default + ".instanceId", Value: "manual"}); err != nil {
		t.Fatal(err)
	}
	agyT3Apply(t, a, "model", "magpie/relay/google/gemini-4-carbon")
	if err := stashPut(before); err != nil {
		t.Fatal(err)
	}
	before = stashLoad()
	agyT3Apply(t, a, "t3sync", "off")
	if err := stashPut(before); err != nil {
		t.Fatal(err)
	}
	if gjson.Get(readFile(t3.Path), t3Default+".instanceId").Str != "manual" || t3Stashed(t3AgyDefault) {
		t.Fatal("a reset restored an obsolete T3 stash")
	}
}

func TestAgyT3SettingsMode(t *testing.T) {
	a, t3 := agyT3Home(t)
	agyT3Apply(t, a, "model", agyT3Model, "t3sync", "on")
	check := func(path string, mode os.FileMode) {
		t.Helper()
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if runtime.GOOS != "windows" && info.Mode().Perm() != mode {
			t.Fatalf("mode %o, want %o", info.Mode().Perm(), mode)
		}
	}
	check(t3.Path, 0o600)
	if err := os.Chmod(t3.Path, 0o640); err != nil {
		t.Fatal(err)
	}
	setPort(t, 3592)
	if err := t3.Sync(); err != nil {
		t.Fatal(err)
	}
	check(t3.Path, 0o640)
	t.Run("linked directory", func(t *testing.T) {
		moveBehindLink(t, filepath.Dir(t3.Path))
		target, err := proc.RealPath(t3.Path)
		if err != nil || target == t3.Path {
			t.Fatalf("missing directory link: %v", err)
		}
		setPort(t, 3593)
		if err := a.Sync(); err != nil {
			t.Fatal(err)
		}
		check(target, 0o640)
		checkAgyT3Gateway(t, target)
	})
	t.Run("symlink", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "settings.json")
		target := filepath.Join(t.TempDir(), "linked.json")
		if err := os.WriteFile(target, []byte("{}"), 0o640); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(target, 0o640); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, path); err != nil {
			if runtime.GOOS == "windows" {
				t.Skipf("symlink unavailable: %v", err)
			}
			t.Fatal(err)
		}
		if err := writeT3Settings(path, []byte(`{"theme":"dark"}`)); err != nil {
			t.Fatal(err)
		}
		if !edit.IsLink(path) || readFile(target) != `{"theme":"dark"}` {
			t.Fatal("settings symlink replaced")
		}
		check(target, 0o640)
	})
}

func TestAgyT3StaleSyncAfterDisconnect(t *testing.T) {
	a, t3 := agyT3Home(t)
	agyT3Apply(t, a, "model", agyT3Model, "t3sync", "on")
	lock, err := os.OpenFile(filepath.Join(appdir.Config(), "t3-settings.lock"), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	t3SettingsMu.Lock()
	if got, err := filelock.TryLock(lock); got || err != nil {
		t3SettingsMu.Unlock()
		t.Fatalf("T3 lock not held on disk: %v", err)
	}
	// Let the real sync finish its launch write while disconnect owns T3.
	ready := make(chan struct{}, 1)
	done := make(chan error, 1)
	go func() {
		done <- edit.Filtered(func(path string, data []byte) []byte {
			if filepath.Base(path) == agyOverride {
				select {
				case ready <- struct{}{}:
				default:
				}
			}
			return data
		}, a.Sync)
	}()
	select {
	case <-ready:
	case err := <-done:
		t3SettingsMu.Unlock()
		t.Fatalf("sync finished before disconnect: %v", err)
	}
	err = clearAgyT3(t3.Path, stashSave)
	t3SettingsMu.Unlock()
	if err := errors.Join(err, <-done); err != nil {
		t.Fatal(err)
	}
	if provider.AgyT3Sync() || edit.HasJSON(t3.Path, t3AgyInstance) || t3Stashed(t3AgyDefault) {
		t.Fatal("queued sync resurrected a disconnected instance")
	}
}
