package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/yetone/magpie/internal/appdir"
	"github.com/yetone/magpie/internal/edit"
	"github.com/yetone/magpie/internal/filelock"
	"github.com/yetone/magpie/internal/filememo"
	"github.com/yetone/magpie/internal/gateway"
	"github.com/yetone/magpie/internal/provider"
	"github.com/yetone/magpie/internal/settings"
)

const (
	t3AgyID         = magpieID + "-antigravity"
	t3AgyInstance   = "providerInstances." + t3AgyID
	t3Default       = "defaultModelSelection"
	t3AgyDefault    = "agy.t3sync.default"
	t3DefaultAbsent = "absent"
	t3GeminiURL     = "GOOGLE_GEMINI_BASE_URL"
)

// Lock order: agy launch files, T3 settings, stash. T3 never calls an adapter.
var agyWiringMu = filelock.Mutex{Path: func() string { return filepath.Join(appdir.Config(), "agy-wiring.lock") }}
var t3SettingsMu = filelock.Mutex{
	Path: func() string { return filepath.Join(appdir.Config(), "t3-settings.lock") },
	Locked: func() {
		// Another process can disconnect while this request holds a catalog.
		filememo.Look(settings.Path())
		current, held := settings.Shared(), provider.HeldSettings()
		if current.AgyT3Sync != held.AgyT3Sync || current.AgyT3Model != held.AgyT3Model ||
			current.AgentEfforts["agy"] != held.AgentEfforts["agy"] || current.Port != held.Port || current.LocalKey != held.LocalKey {
			provider.Changed()
		}
	},
}

type agyT3Link struct {
	path      string
	model     func() string
	gw        func() string
	files     []string
	stashKeys []string
	shell     func()
	check     func() string
}

func agyT3Path(home string) string {
	return filepath.Join(t3Base(home), "userdata", "settings.json")
}

// Both local adapters own the same T3 instance and route.
func (link agyT3Link) attach(a *Agent) {
	link.check = a.Check
	a.agyT3 = &link
	a.Fields = append(a.Fields, link.field())
	if effort := a.Field("effort"); effort != nil {
		effort.Set = link.setEffort
	}
	model := a.Field("model")
	set := model.Set
	model.Set = func(v string) error {
		var changed bool
		return link.change(func() error {
			before := link.model()
			// A deliberate level pick also selects T3's default.
			changed = agyLevelOf(v) != agyLevelOf(before) || v != before && v != agyLevelOf(v)
			return set(v)
		}, func() error {
			if !usesMagpie(v) {
				return clearAgyT3(link.path, stashSave)
			}
			return link.sync(v, changed)
		})
	}
	refresh := a.Sync
	a.Sync = func() error {
		var m string
		return link.change(func() error {
			if err := refresh(); err != nil {
				return err
			}
			m = link.model()
			return nil
		}, func() error {
			if usesMagpie(m) {
				return link.sync(m, false)
			}
			return nil
		})
	}
	a.Check = func() string {
		// Port migration must also catch a stale T3 endpoint.
		if why := link.check(); why != "" || !provider.AgyT3Sync() || !usesMagpie(link.model()) {
			return why
		}
		return link.off()
	}
	// Uninstall can remove the launch file before disconnecting T3.
	beside, unwire := a.Beside, a.Unwire
	a.Beside = func() bool { return provider.AgyT3Sync() || beside != nil && beside() }
	a.Unwire = func() error {
		return link.change(func() error {
			if unwire != nil {
				return unwire()
			}
			if provider.AgyT3Sync() && usesMagpie(link.model()) {
				return set("")
			}
			return nil
		}, func() error { return clearAgyT3(link.path, stashSave) })
	}
}

// A catalog hold can predate another process's launch or settings edit.
func (link agyT3Link) lockWiring() {
	agyWiringMu.Lock()
	for _, path := range link.files {
		filememo.Look(path)
	}
	filememo.Look(settings.Path())
}

// Commit T3 last. If either side fails, put back only this adapter's
// files and stash entries before rebuilding its shell command.
func (link agyT3Link) change(write, follow func() error) error {
	link.lockWiring()
	defer agyWiringMu.Unlock()
	before, err := stashLoadChecked()
	if err != nil {
		return err
	}
	err = edit.Atomically(func() error {
		if err := write(); err != nil {
			return err
		}
		t3SettingsMu.Lock()
		defer t3SettingsMu.Unlock()
		if !provider.AgyT3Sync() {
			return nil
		}
		return follow()
	}, link.files...)
	if err == nil {
		return nil
	}
	restore := map[string]string{}
	now := stashShared()
	for _, key := range link.stashKeys {
		if now[key] != before[key] {
			restore[key] = before[key]
		}
	}
	err = errors.Join(err, stashSave(restore))
	link.shell()
	return err
}

func (link agyT3Link) field() Field {
	return Field{
		Key: "t3sync", Label: "T3 Code", Quiet: true,
		Get: func() string {
			// A missing instance is drift. The switch still controls the route.
			if provider.AgyT3Sync() {
				return "on"
			}
			return ""
		},
		Set: func(v string) error {
			switch strings.ToLower(strings.TrimSpace(v)) {
			case "on", "true", "1":
				link.lockWiring()
				defer agyWiringMu.Unlock()
				model := link.model()
				t3SettingsMu.Lock()
				defer t3SettingsMu.Unlock()
				return link.sync(model, true)
			case "", "off", "false", "0":
				t3SettingsMu.Lock()
				defer t3SettingsMu.Unlock()
				return clearAgyT3(link.path, stashSave)
			}
			return fmt.Errorf("T3 Code sync is on or off, not %q", v)
		},
		Options: func(map[string]string) []Option {
			if usesMagpie(link.model()) || provider.AgyT3Sync() {
				return []Option{{Value: "on"}}
			}
			return nil
		},
	}
}

func (link agyT3Link) setEffort(level string) error {
	link.lockWiring()
	defer agyWiringMu.Unlock()
	model := link.model()
	t3SettingsMu.Lock()
	defer t3SettingsMu.Unlock()
	previous := provider.AgentEffort("agy")
	if err := provider.SetAgentEffort("agy", level); err != nil {
		return err
	}
	if !provider.AgyT3Sync() {
		return nil
	}
	if err := link.sync(model, true); err != nil {
		return errors.Join(err, provider.SetAgentEffort("agy", previous))
	}
	return nil
}

// Only a missing file starts fresh. Leave empty or truncated JSON for repair.
func readT3Settings(path string) ([]byte, error) {
	// Instance merges use edit.GetJSON, which can hold a pre-lock read.
	filememo.Look(path)
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	data := edit.TrimBOM(raw)
	if !json.Valid(data) || !gjson.ParseBytes(data).IsObject() {
		return nil, fmt.Errorf("%s: expected a JSON object", path)
	}
	for _, key := range []string{"providerInstances", t3AgyInstance, t3AgyInstance + ".config"} {
		if v := gjson.GetBytes(data, key); v.Exists() && !v.IsObject() {
			return nil, fmt.Errorf("%s: expected an object at %s", path, key)
		}
	}
	if env := gjson.GetBytes(data, t3AgyInstance+".environment"); env.Exists() && !env.IsArray() {
		return nil, fmt.Errorf("%s.environment must be an array", t3AgyInstance)
	}
	return raw, nil
}

// WriteAtomic preserves the target's mode, so create new key files privately.
func writeT3Settings(path string, out []byte) error {
	target, err := edit.Target(path)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if errors.Is(err, os.ErrExist) {
		return edit.WriteAtomic(target, out)
	}
	if err != nil {
		return err
	}
	if err = f.Close(); err == nil {
		err = edit.WriteAtomic(target, out)
	}
	if err != nil {
		return errors.Join(err, os.Remove(target))
	}
	return nil
}

// The driver clears GEMINI_API_KEY from the environment, so the key goes
// in config. Keep every environment entry except the gateway URL as given.
func agyT3InstanceEdits(raw []byte, gw string) []edit.KV {
	inst := gjson.GetBytes(raw, t3AgyInstance)
	env := inst.Get("environment")
	var vars []any
	for _, item := range env.Array() {
		if item.Get("name").String() != t3GeminiURL {
			vars = append(vars, json.RawMessage(item.Raw))
		}
	}
	vars = append(vars, map[string]any{"name": t3GeminiURL, "value": t3AgyBaseURL(gw), "sensitive": false})
	set := []edit.KV{
		{Path: t3AgyInstance + ".driver", Value: "antigravity"},
		{Path: t3AgyInstance + ".config.authMethod", Value: "gemini-api-key"},
		{Path: t3AgyInstance + ".config.apiKey", Value: agentKeyAt(gateway.T3AgyKey, gw)},
		{Path: t3AgyInstance + ".environment", Value: vars},
	}
	if !inst.Get("displayName").Exists() {
		set = append(set, edit.KV{Path: t3AgyInstance + ".displayName", Value: "magpie · Antigravity"})
	}
	if !inst.Get("enabled").Exists() {
		set = append(set, edit.KV{Path: t3AgyInstance + ".enabled", Value: true})
	}
	bin := gjson.GetBytes(raw, "providerInstances.antigravity.config.binaryPath")
	if bin.Type == gjson.String && strings.TrimSpace(bin.Str) != "" && !inst.Get("config.binaryPath").Exists() {
		set = append(set, edit.KV{Path: t3AgyInstance + ".config.binaryPath", Value: bin.Str})
	}
	return set
}

// A rotated key still belongs to a connected instance at this gateway.
func (link *agyT3Link) canRekey() bool {
	return link != nil && provider.AgyT3Sync() && link.check() == "" && link.urlOff() == ""
}

func (link agyT3Link) urlOff() string {
	gw := link.gw()
	url, _ := edit.GetJSON(link.path, t3AgyInstance+`.environment.#(name=="GOOGLE_GEMINI_BASE_URL").value`)
	if want := t3AgyBaseURL(gw); url != want {
		return whatsOff("T3 Code", link.path, t3GeminiURL, url, want)
	}
	return ""
}

func (link agyT3Link) off() string {
	if why := link.urlOff(); why != "" {
		return why
	}
	key, _ := edit.GetJSON(link.path, t3AgyInstance+".config.apiKey")
	if want := agentKeyAt(gateway.T3AgyKey, link.gw()); !keyHolds(key, want) {
		return whatsOff("T3 Code", link.path, "apiKey", key, want)
	}
	return ""
}

// T3's own sync refreshes an existing instance and leaves the default alone.
func syncAgyT3Gateway(path string, gw func() string) error {
	t3SettingsMu.Lock()
	defer t3SettingsMu.Unlock()
	if !provider.AgyT3Sync() {
		return nil
	}
	raw, err := readT3Settings(path)
	if err != nil || !gjson.GetBytes(raw, t3AgyInstance).Exists() {
		return err
	}
	// The lock refreshes settings after another process moves the port.
	set := agyT3InstanceEdits(raw, gw())
	out, err := edit.PatchJSON(raw, set, nil)
	if err != nil {
		return err
	}
	return writeT3Settings(path, out)
}

// A level on agy's model takes precedence over the row's. T3 accepts
// only four values for thought_level.
func agyT3Selection(model string) map[string]any {
	base := agyLevelOf(model)
	bare := base[strings.LastIndexByte(base, '/')+1:]
	if !strings.HasPrefix(strings.ToLower(bare), "gemini-") {
		bare = "antigravity-default"
	}
	selection := map[string]any{"instanceId": t3AgyID, "model": bare}
	level := provider.AgentEffort("agy")
	if base != model {
		level = model[len(base)+1:]
	}
	switch level {
	case "low", "medium", "high", "xhigh":
		selection["options"] = []map[string]string{{"id": "thought_level", "value": level}}
	}
	return selection
}

// The caller holds t3SettingsMu across both writes so a background sync
// can't overwrite a model just picked in agy.
func (link agyT3Link) sync(model string, selectDefault bool) error {
	ref, ok := strings.CutPrefix(agyLevelOf(model), magpieID+"/")
	if !ok || !isMagpie(ref) {
		return errors.New("pick a magpie model for Antigravity CLI before syncing T3 Code")
	}
	raw, err := readT3Settings(link.path)
	if err != nil {
		return err
	}
	set := agyT3InstanceEdits(raw, link.gw())
	current := gjson.GetBytes(raw, t3Default)
	ours := current.Get("instanceId").String() == t3AgyID
	if selectDefault || ours {
		set = append(set, edit.KV{Path: t3Default, Value: agyT3Selection(model)})
	}
	out, err := edit.PatchJSON(raw, set, nil)
	if err != nil {
		return err
	}
	if selectDefault && !ours {
		return link.takeDefault(current, out, ref)
	}
	return link.save(out, ref)
}

// Each takeover replaces the last manual choice we need to restore.
func (link agyT3Link) takeDefault(current gjson.Result, out []byte, ref string) error {
	saved, err := stashLoadChecked()
	if err != nil {
		return err
	}
	prev := saved[t3AgyDefault]
	value := current.Raw
	if !current.Exists() {
		value = t3DefaultAbsent
	}
	if err := stashSave(map[string]string{t3AgyDefault: value}); err != nil {
		return err
	}
	if err := link.save(out, ref); err != nil {
		return errors.Join(err, stashSave(map[string]string{t3AgyDefault: prev}))
	}
	return nil
}

func (link agyT3Link) save(out []byte, ref string) error {
	if provider.AgyT3Sync() && provider.AgyT3Model() == ref {
		return writeT3Settings(link.path, out)
	}
	return edit.Atomically(func() error {
		if err := writeT3Settings(link.path, out); err != nil {
			return err
		}
		return provider.SetAgyT3(true, ref)
	}, link.path)
}

// Restore the old default only while agy's instance is still the default.
func clearAgyT3(path string, save func(map[string]string) error) error {
	prevSync, prevModel := provider.AgyT3Sync(), provider.AgyT3Model()
	raw, err := readT3Settings(path)
	if err != nil || !prevSync {
		return err
	}
	saved, err := stashLoadChecked()
	if err != nil {
		return err
	}
	if raw != nil {
		out, err := removeAgyT3(raw, saved[t3AgyDefault])
		if err != nil {
			return err
		}
		if err := writeT3Settings(path, out); err != nil {
			return err
		}
	}
	err = provider.SetAgyT3(false, "")
	if err == nil && saved[t3AgyDefault] != "" {
		if err = save(map[string]string{t3AgyDefault: ""}); err != nil {
			err = errors.Join(err, provider.SetAgyT3(prevSync, prevModel))
		}
	}
	if err != nil && raw != nil {
		return errors.Join(err, writeT3Settings(path, raw))
	}
	return err
}

func removeAgyT3(raw []byte, saved string) ([]byte, error) {
	del := []string{t3AgyInstance}
	var set []edit.KV
	if gjson.GetBytes(raw, t3Default+".instanceId").String() == t3AgyID {
		if saved == "" || saved == t3DefaultAbsent {
			del = append(del, t3Default)
		} else {
			if !json.Valid([]byte(saved)) {
				return nil, errors.New("invalid stashed T3 Code default model selection")
			}
			set = append(set, edit.KV{Path: t3Default, Value: json.RawMessage(saved)})
		}
	}
	return edit.PatchJSON(raw, set, del)
}
