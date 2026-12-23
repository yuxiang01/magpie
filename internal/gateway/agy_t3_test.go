package gateway

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/yetone/magpie/internal/access"
	"github.com/yetone/magpie/internal/provider"
	"github.com/yetone/magpie/internal/settings"
)

const agyT3Target = "aiboys-gemini/gemini-4-neon"

func agyT3Setup(t *testing.T) *agySubagentUpstream {
	t.Helper()
	u := agySubagentSetup(t)
	for id, models := range map[string][]string{
		"aiboys-gemini": {"gemini-4-neon", "gemini-4-hydrogen", "gemini-4-carbon", "gemini-4-argon"},
		"other":         {"gemini-4-neon", "gemini-4-hydrogen", "gemini-3.8-flash"},
		"openrouter":    {"google/gemini-4-neon", "google/gemini-4-hydrogen", "elsewhere/gemini-4-argon"},
		"deepseek":      {"deepseek-v4.1-flash"},
	} {
		if err := provider.Save(provider.Provider{ID: id, Name: id, Key: "k", Gemini: agyRelayURL(t) + "/v1beta", Models: models}); err != nil {
			t.Fatal(err)
		}
	}
	if err := provider.SetAgySubagentModel("relay/sub"); err != nil {
		t.Fatal(err)
	}
	return u
}

func TestAgyT3Routing(t *testing.T) {
	agyT3Setup(t)
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	r.Header.Set("X-Goog-Api-Key", TokenFor(T3AgyKey))
	if agentOf(r) != "agy" || !t3AgyRequest(r) {
		t.Fatal("T3 agy key not attributed to agy")
	}
	pick := func(name string) *SubagentPick { return agySubagentPick(r, agentOf(r), provider.Gemini, name, name) }
	if got := pick("gemini-3.8-flash"); got != nil {
		t.Fatalf("sync off: %+v", got)
	}
	if err := settings.Edit(func(s *settings.Settings) error { s.AgyT3Sync = true; return nil }); err != nil {
		t.Fatal(err)
	}
	provider.Changed()
	if got := pick("gemini-3.8-flash"); got != nil {
		t.Fatalf("empty target: %+v", got)
	}
	for _, c := range []struct{ target, name, want string }{
		{agyT3Target, "gemini-4-neon", agyT3Target},
		{agyT3Target, "gemini-4-hydrogen", "aiboys-gemini/gemini-4-hydrogen"},
		{agyT3Target, "models/gemini-4-carbon", "aiboys-gemini/gemini-4-carbon"},
		{agyT3Target, "gemini-4-argon", "aiboys-gemini/gemini-4-argon"},
		{agyT3Target, "gemini-3.8-flash", agyT3Target},
		{"openrouter/google/gemini-4-neon", "gemini-4-hydrogen", "openrouter/google/gemini-4-hydrogen"},
		{"openrouter/google/gemini-4-neon", "gemini-4-argon", "openrouter/google/gemini-4-neon"},
		{"auto/gemini-4-neon", "gemini-4-hydrogen", "auto/gemini-4-hydrogen"},
		{"auto/gemini-4-neon", "gemini-3.8-flash", "auto/gemini-4-neon"},
		{"deepseek/deepseek-v4.1-flash", "gemini-4-argon", "deepseek/deepseek-v4.1-flash"},
	} {
		if err := provider.SetAgyT3(true, "magpie/"+c.target+":high"); err != nil {
			t.Fatal(err)
		}
		if got := pick(c.name); !got.Moved() || got.To != c.want || got.Asked != c.name {
			t.Errorf("%s, %s: %+v, want %s", c.target, c.name, got, c.want)
		}
	}
	if pick("relay/lead") != nil || pick("other") != nil || agySubagentPick(r, "agy", provider.Chat, "gemini-4-neon", "") != nil {
		t.Fatal("rewrote a custom name or another protocol")
	}
}

func TestAgyT3Requests(t *testing.T) {
	u := agyT3Setup(t)
	if err := provider.SetAgyT3(true, agyT3Target); err != nil {
		t.Fatal(err)
	}
	s := New()
	for _, c := range []struct{ key, fixture, upstream string }{
		{T3AgyKey, "flash", "gemini-4-neon"},
		{T3AgyKey, "swarm", "gemini-4-hydrogen"},
		{"agy", "flash", "sub"},
		{T3AgyKey, "lead", "lead"},
	} {
		if code, body := agySubagentAsk(t, s, c.key, agySubagentRead(t, c.fixture)); code != http.StatusOK {
			t.Fatalf("%s: %d %s", c.fixture, code, body)
		}
		if path, _ := u.seen(); path != "/v1beta/models/"+c.upstream+":streamGenerateContent" {
			t.Errorf("%s %s reached %s", c.key, c.fixture, path)
		}
	}
}

func TestAgyT3Permissions(t *testing.T) {
	agyT3Setup(t)
	const name = "gemini-4-hydrogen"
	if err := provider.SetAgyT3(true, agyT3Target); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	r.Header.Set("X-Goog-Api-Key", TokenFor(T3AgyKey))
	check := func(allowed, target, reason string) {
		t.Helper()
		req := r
		if allowed != "" {
			req = r.WithContext(access.WithIdentity(r.Context(), access.Identity{KeyID: "held", Models: []string{allowed}}))
		}
		got := agySubagentPick(req, agentOf(req), provider.Gemini, name, name)
		if got == nil || *got != (SubagentPick{Asked: name, To: target, Kept: reason}) {
			t.Errorf("allowed %q: %+v, want %s kept %q", allowed, got, target, reason)
		}
	}
	check(agyT3Target, agyT3Target, "")
	check("relay/sub", agyT3Target, "the gateway key may not use it")
	if err := provider.DisableModels("aiboys-gemini/" + name); err != nil {
		t.Fatal(err)
	}
	check("", agyT3Target, "")
	if err := provider.DisableModels(agyT3Target); err != nil {
		t.Fatal(err)
	}
	check("", agyT3Target, "it is disabled in magpie")
	if err := provider.SetAgyT3(true, "relay/missing"); err != nil {
		t.Fatal(err)
	}
	check("", "relay/missing", "magpie doesn't serve it now")
}

func TestAgyT3GuardedRequests(t *testing.T) {
	u := agyT3Setup(t)
	t.Setenv("MAGPIE_ADDR", "")
	if err := provider.SetAgyT3(true, agyT3Target); err != nil {
		t.Fatal(err)
	}
	if err := access.ConfigureLAN(true, false); err != nil {
		t.Fatal(err)
	}
	serve := New().Handler()
	f := agySubagentRead(t, "swarm")
	for _, c := range []struct {
		name, from, prefix string
		localKey           bool
	}{
		{"loopback", "127.0.0.1:50123", "", false},
		{"local key", "127.0.0.1:50123", "", true},
		{"LAN key", "192.0.2.20:50123", AgentPath + T3AgyKey, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			setKeyHere(t, c.localKey)
			key := OwnKeyFor(T3AgyKey)
			if c.prefix != "" {
				key = access.LANSecret()
			}
			r := httptest.NewRequest(http.MethodPost, c.prefix+f.Path, strings.NewReader(string(f.Body)))
			r.RemoteAddr, r.Host = c.from, "127.0.0.1:3591"
			r.URL.RawPath = r.URL.Path
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("X-Goog-Api-Key", key)
			h := lanGuard(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if agentOf(req) != "agy" || !t3AgyRequest(req) || req.URL.Path != r.URL.Path[len(c.prefix):] || req.URL.RawPath != req.URL.Path || req.RequestURI != f.Path {
					t.Fatalf("lost T3 identity or path: agent=%q, path=%s, raw=%s", agentOf(req), req.URL.Path, req.URL.RawPath)
				}
				if id, ok := keyNamed(req); c.prefix == "" && (!ok || id != T3AgyKey) {
					t.Fatalf("agent key resolved to %q", id)
				}
				serve.ServeHTTP(w, req)
			}))
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if path, _ := u.seen(); w.Code != http.StatusOK || path != "/v1beta/models/gemini-4-hydrogen:streamGenerateContent" {
				t.Fatalf("upstream %s: %d %s", path, w.Code, w.Body.String())
			}
		})
	}
}

func TestAgyT3GroupRequests(t *testing.T) {
	u := agyT3Setup(t)
	// The selected group includes a sibling group for Hydrogen, but none for Flash.
	for _, group := range []provider.Group{
		{Name: "gemini-4-hydrogen", Members: []string{"aiboys-gemini/gemini-4-hydrogen"}},
		{Name: "gemini-4-neon", Members: []string{agyT3Target, "group/gemini-4-hydrogen"}, Routing: provider.Ordered},
	} {
		if err := provider.SaveGroup(group); err != nil {
			t.Fatal(err)
		}
	}
	if err := provider.SetAgyT3(true, "group/gemini-4-neon"); err != nil {
		t.Fatal(err)
	}
	s := New()
	for fixture, model := range map[string]string{"swarm": "gemini-4-hydrogen", "flash": "gemini-4-neon"} {
		if code, body := agySubagentAsk(t, s, T3AgyKey, agySubagentRead(t, fixture)); code != http.StatusOK {
			t.Fatalf("%s: %d %s", fixture, code, body)
		}
		if path, _ := u.seen(); path != "/v1beta/models/"+model+":streamGenerateContent" {
			t.Errorf("%s reached %s, want %s", fixture, path, model)
		}
		last := s.trace.routes[len(s.trace.routes)-1]
		if last.Group == nil || last.Group.ID != model {
			t.Errorf("%s used group %+v, want %s", fixture, last.Group, model)
		}
	}
}
