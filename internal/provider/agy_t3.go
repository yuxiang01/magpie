package provider

import (
	"fmt"
	"slices"
	"strings"

	"github.com/yetone/magpie/internal/settings"
)

// T3's Antigravity instance has its own route, which follows provider renames.
func AgyT3Sync() bool { return heldSettings().AgyT3Sync }

func AgyT3Model() string {
	id := strings.TrimSpace(heldSettings().AgyT3Model)
	if id == "" {
		return ""
	}
	return RenamedRef(id)
}

// AgyLevelNames are the thinking levels accepted by agy's custom models.
var AgyLevelNames = []string{"low", "medium", "high", "xhigh", "max"}

// SetAgyT3 saves the switch and route together. Strip agy's launch prefix
// and effort suffix, keeping colons that belong to the model name.
func SetAgyT3(on bool, model string) error {
	id := ""
	if on {
		id = strings.TrimPrefix(strings.TrimSpace(model), "magpie/")
		if i := strings.LastIndexByte(id, ':'); i >= 0 && slices.Contains(AgyLevelNames, id[i+1:]) {
			id = id[:i]
		}
		if pid, name, ok := strings.Cut(id, "/"); !ok || pid == "" || name == "" {
			return fmt.Errorf("pick a magpie model (provider/model) for Antigravity CLI in T3 Code, got %q", model)
		}
	}
	if err := settings.Edit(func(s *settings.Settings) error {
		s.AgyT3Sync, s.AgyT3Model = on, id
		return nil
	}); err != nil {
		return err
	}
	Changed()
	return nil
}
